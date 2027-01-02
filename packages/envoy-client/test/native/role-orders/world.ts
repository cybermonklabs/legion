import type { HostWord, MailHost, RoleGiven, RoleNotice } from "../../../src/native/host";
import { isStaying } from "../../../src/native/lease";
import type { EndTimes, Role, RoleAnswer, RoleRequest } from "../../../src/native/role";
import type { RoleActor, RoleActorOptions } from "../../../src/native/role-actor";
import { KNOWN } from "../envelope-text";
import { asksWho, Calls, epochOf, type Flight, type Verb } from "./calls";
import { RoleChecks } from "./checks";
import { RoleJudge, type Word } from "./judge";
import { HOLDS_IT, ME, ROLE, RoleService } from "./service";

const START_MS = 1_800_000_000_000;
const HEARTBEAT_MS = 90_000;
const NAMED_MS = 60_000;
const LONGEST_NAMED_MS = 14 * 60_000;
const ARRIVES_AT_LAST_MS = 605_000;
const REST_MS = 18 * 60_000;
const LOOKS_ARE_OVER_MS = 15 * 60_000;
const MOST_CALLS = 400;
const MOST_STEPS_AT_ONCE = 100;
const ENDS_SOON_MS = 1_000;
const ENDS_MS = 10_000;

const LAST_SESSION = "s0";
const HIDDEN_SESSION = "s4";

const VERBS = ["claim", "read", "release", "receipt"] as const;
const FATES = ["arrives", "served", "newest served", "lost", "told to wait"] as const;

const OTHER_EVENTS = [
  "want",
  "want after another session",
  "take",
  "take blind",
  "take what it holds",
  "release",
  "hand back",
  "handled",
  "put off",
  "ask",
  "ends soon",
  "ends",
  "releases inside the next word",
  "ends inside the next word",
  "other takes",
  "other releases",
  "other hands back",
  "other goes away",
  "hidden session holds",
  "last session holds",
  "leases are lost",
  "an old lease comes back",
  "the lease before comes back",
  "earlier process holds",
  "earlier process ends",
  "rights go",
  "rights come",
  "connection",
  "connection breaks",
  "push",
  "beat",
  "time",
  "a second",
  "the last share",
  "claim answer lost",
  "receipt answer lost",
  "release answer lost",
  "claim told to wait long",
  "release told to wait long",
  "release told to wait long and carried out",
  "read told to wait for a holder in doubt",
  "claim refused in its own name",
  "claim refused without a name",
  "old claim arrives",
  "old claim answers",
  "claim newest arrives",
  "read newest arrives",
  "claim arrives again",
  "pages are slow",
  "a page comes",
  "a quarter of an hour",
  "a slow look",
] as const;

export type OrderEvent =
  | (typeof OTHER_EVENTS)[number]
  | `${(typeof VERBS)[number]} ${(typeof FATES)[number]}`;

export const EVENTS: readonly OrderEvent[] = [
  ...OTHER_EVENTS,
  ...VERBS.flatMap((verb) => FATES.map((fate) => `${verb} ${fate}` as const)),
];

export const MAY_REFUSE_AFTER_A_CHANGE: ReadonlySet<OrderEvent> = new Set<OrderEvent>([
  "push",
  "the last share",
]);

export interface OrderLibrary {
  readonly RoleActor: new (options: RoleActorOptions) => RoleActor;
  readonly endTimes: (now: number, withinMs: number) => EndTimes;
  readonly hasEnded: (role: Role, now: number, isCutOff: boolean) => boolean;
  readonly endsWithinMs?: number;
}

interface Timer {
  readonly at: number;
  readonly run: () => void;
}

export class OrderWorld {
  readonly service = new RoleService();
  readonly calls = new Calls();
  readonly judge = new RoleJudge(this.calls, this.service, START_MS);
  readonly checks = new RoleChecks(
    this.calls,
    this.service,
    this.judge,
    () => this.#actor.role.mail.held && isStaying(this.#actor.role.lease)
  );
  readonly #library: OrderLibrary;
  readonly #actor: RoleActor;
  readonly #later: (() => void)[] = [];
  #now = START_MS;
  #timer: Timer | undefined;
  #give: ((word: HostWord) => void) | undefined;
  #asks = 0;
  #arePagesSlow = false;
  #inside: "release" | "end" | undefined;
  #until: EndTimes | undefined;
  #overAt: number | undefined;

  constructor(library: OrderLibrary) {
    this.#library = library;
    this.service.hidden.add(HIDDEN_SESSION);
    const host: MailHost = {
      give: (item) => this.#given(item),
      tell: (_role, notice) => this.#told(notice),
      tellSession: () => {},
    };
    this.#actor = new library.RoleActor({
      name: ROLE,
      me: ME,
      read: () => KNOWN,
      shows: () => true,
      random: () => 0,
      end: () => this.#until,
      clock: {
        now: () => this.#now,
        setTimer: (ms, run) => {
          const timer = { at: this.#now + Math.max(0, ms), run };
          this.#timer = timer;
          return () => {
            if (this.#timer === timer) this.#timer = undefined;
          };
        },
      },
      host,
      send: (request, answer) => this.#sent(request, answer),
      holder: (ask, answer) => this.judge.isAnswered(ask, answer !== "not-known", this.#now),
      moved: () => {},
      line: () => {},
      failed: () => {},
    });
    this.#actor.on({ kind: "up" });
  }

  get faults(): readonly string[] {
    return this.judge.faults;
  }

  get isActLeft(): boolean {
    return this.#inside !== undefined;
  }

  play(event: OrderEvent): boolean {
    if (this.#overAt !== undefined) return this.#playOver(event);
    const isPlayed = this.#play(event);
    if (isPlayed) this.#settlesAll();
    return isPlayed;
  }

  rest(answered: Set<string> = new Set()): void {
    if (this.#isDown && this.#overAt === undefined) this.play("connection");
    if (this.#overAt === undefined && this.#run(REST_MS, answered) === "played before") return;
    if (this.#overAt !== undefined) this.#judgeEnd(this.#overAt);
    else if (this.calls.all.length <= MOST_CALLS) this.judge.rested(this.#now);
  }

  #sent(request: RoleRequest, answer: Flight["answer"]): () => void {
    if (this.calls.all.length >= MOST_CALLS) {
      this.judge.fail("calls go round without a pause");
      return () => {};
    }
    const flight = this.calls.sent(request, answer, {
      sentAt: this.#now,
      isAllowed: this.service.isAllowed,
      word: this.judge.words,
      isLost: false,
    });
    this.judge.sent(flight, this.#now, this.#until?.receipts ?? Number.POSITIVE_INFINITY);
    this.checks.sent(flight, this.#now);
    if (request.verb === "catchup" && !this.#arePagesSlow) {
      this.#later.push(() => {
        if (this.calls.isHere(flight)) this.#deliver(flight);
      });
    }
    return () => {
      flight.isOpen = false;
    };
  }

  #serve(flight: Flight): RoleAnswer {
    flight.isServed = true;
    flight.served ??= this.#answerTo(flight);
    flight.servedAt ??= this.service.changes;
    if (flight.turn === undefined) {
      this.calls.turns += 1;
      flight.turn = this.calls.turns;
    }
    return flight.served;
  }

  #answerTo(flight: Flight): RoleAnswer {
    const isLate = !this.calls.isHere(flight) || flight.isLost;
    return this.service.answer(flight.request, flight.isAllowed, this.#now, isLate);
  }

  #deliver(flight: Flight): void {
    const answer = this.#serve(flight);
    const isHeard = this.calls.isHere(flight);
    flight.isLost = true;
    if (flight.connection === this.calls.connection) this.judge.reached(flight, answer, this.#now);
    if (!isHeard) return;
    flight.isSettled = true;
    flight.isOpen = false;
    if (this.judge.isPassedOver(flight, answer)) {
      this.judge.looked(flight, answer, this.#now);
      flight.answer(answer);
      this.#settle();
      return;
    }
    const { newest } = this.judge;
    const after = this.judge.answered(flight, answer, this.#now);
    const check = this.checks.answered(flight, answer, this.#now, newest, after);
    flight.answer(answer);
    this.#settle();
    if (this.#overAt !== undefined) return;
    after.settled();
    check();
  }

  #putOff(verb: Verb, ms: number, epoch?: bigint): boolean {
    const flight = this.calls.first(verb);
    if (flight === undefined || (flight.isServed && verb !== "claim")) return false;
    Object.assign(flight, { isServed: true, isLost: true, isSettled: true, isPutOff: true });
    flight.putOffAfter = this.calls.all.length;
    flight.isOpen = false;
    this.judge.rests(verb, this.#now + ms);
    const isClaiming = epoch && this.judge.putOffWith(flight, epoch, this.#now);
    const named = epoch === undefined ? {} : { holder_epoch: epoch };
    flight.answer({ result: "unavailable", retry_after_ms: ms, ...named });
    if (isClaiming) {
      this.#settle();
      isClaiming();
    }
    return true;
  }

  #given(item: RoleGiven): void {
    if (item.kind !== "copy") return;
    const { judge } = this;
    if (!this.service.hasMessage) judge.fail("a finished message comes again");
    if (judge.isHandled) {
      judge.isPassedOn = false;
      this.#later.push(() => item.answer("handled-before"));
      return;
    }
    if (judge.isLetGo) judge.fail("the host gets a message of a role that it has let go");
    else if (!judge.isHeard) judge.fail("the host gets a message before it has heard held");
    this.#give = item.answer;
    judge.isWithHost = true;
  }

  #told(notice: RoleNotice): void {
    this.judge.hears(notice, this.#now);
    this.checks.hears(notice, this.#now);
    const inside = this.#inside;
    if (inside === undefined || ["silent", "answers", "newer"].includes(notice.kind)) return;
    this.#inside = undefined;
    if (inside === "release") this.#says("release");
    else this.#ends(ENDS_SOON_MS);
  }

  #says(kind: Word["kind"], seen?: bigint, previous?: string): void {
    this.judge.says(kind, seen, this.#now, previous);
    this.checks.says(this.#now);
    if (kind === "want") this.#actor.on({ kind, ...(previous === undefined ? {} : { previous }) });
    else if (kind === "take") this.#actor.on({ kind, ...(seen === undefined ? {} : { seen }) });
    else this.#actor.on({ kind: "let-go", mode: kind });
  }

  #ends(withinMs: number): void {
    if (this.#until !== undefined) return;
    const { endTimes, endsWithinMs = withinMs } = this.#library;
    this.#until = endTimes(this.#now, endsWithinMs);
    this.judge.endedAt = this.#now;
    this.judge.moves += 1;
    this.#actor.on({ kind: "end" });
  }

  #settle(): void {
    for (let act = this.#later.shift(); act !== undefined; act = this.#later.shift()) act();
    if (this.#until === undefined || this.#overAt !== undefined) return;
    const isLast = this.#now >= this.#until.last;
    if (!isLast && !this.#library.hasEnded(this.#actor.role, this.#now, this.#isDown)) return;
    this.#overAt = this.#now;
    this.#actor.end();
  }

  #settlesAll(): void {
    this.#settle();
    if (this.#overAt === undefined) this.checks.settled(this.#now);
  }

  #playOver(event: OrderEvent): boolean {
    if (event !== "claim arrives" && event !== "old claim arrives") return false;
    const flight = this.calls.of("claim").find((claim) => this.calls.isOnItsWay(claim));
    if (flight === undefined || !this.judge.isYoung(flight, this.#now)) return false;
    this.#serve(flight);
    return true;
  }

  #play(event: OrderEvent): boolean {
    const { service, judge, calls } = this;
    const { word } = judge;
    const hold = service.holdAt(this.#now);
    const isEnding = this.#until !== undefined;
    switch (event) {
      case "want":
      case "want after another session":
        if (isEnding) return false;
        this.#says("want", undefined, event === "want" ? undefined : LAST_SESSION);
        return true;
      case "take":
        if (isEnding || hold === undefined || service.ours !== undefined) return false;
        if (service.hidden.has(hold.session)) return false;
        this.#says("take", hold.epoch);
        return true;
      case "take what it holds": {
        const { ours } = service;
        if (isEnding || ours === undefined || ours.handedBack) return false;
        if (!judge.known.has(ours.epoch) || judge.over.has(ours.epoch)) return false;
        this.#says("take", ours.epoch);
        return true;
      }
      case "take blind":
        if (isEnding) return false;
        this.#says("take");
        return true;
      case "release":
      case "hand back":
        if (isEnding || word === undefined) return false;
        this.#says(event === "release" ? "release" : "hand_back");
        return true;
      case "handled": {
        const answer = this.#give;
        if (answer === undefined) return false;
        this.#give = undefined;
        Object.assign(judge, { isWithHost: false, isHandled: true, isPassedOn: judge.isOfOther });
        answer("handled");
        return true;
      }
      case "put off": {
        const answer = this.#give;
        if (answer === undefined) return false;
        this.#give = undefined;
        judge.isWithHost = false;
        answer("not-now");
        return true;
      }
      case "ask":
        if (isEnding || judge.question !== undefined) return false;
        this.#asks += 1;
        judge.asks(this.#asks, this.#now);
        this.#actor.on({ kind: "who", ask: this.#asks });
        return true;
      case "ends soon":
      case "ends":
        if (isEnding || word === undefined) return false;
        this.#ends(event === "ends" ? ENDS_MS : ENDS_SOON_MS);
        return true;
      case "releases inside the next word":
      case "ends inside the next word":
        if (this.#inside !== undefined || !judge.isWish || isEnding) return false;
        this.#inside = event.startsWith("ends") ? "end" : "release";
        return true;
      case "other takes":
        service.grant(hold?.session === "s2" ? "s3" : "s2", "x", this.#now);
        if (word !== undefined) word.mustWin = false;
        return true;
      case "other releases":
        if (hold === undefined || hold.session === ME.session) return false;
        service.hold = undefined;
        return true;
      case "other hands back":
        if (hold === undefined || hold.session === ME.session || hold.handedBack) return false;
        service.handBack(this.#now);
        return true;
      case "other goes away":
        if (hold === undefined || hold.session === ME.session) return false;
        if (service.otherState === "gone") return false;
        service.otherState = service.otherState === "live" ? "unresponsive" : "gone";
        return true;
      case "last session holds":
        if (hold?.session === LAST_SESSION || service.ours !== undefined) return false;
        service.grant(LAST_SESSION, ME.process, this.#now);
        if (word !== undefined) word.mustWin = false;
        return true;
      case "hidden session holds":
        if (hold?.session === HIDDEN_SESSION) return false;
        service.grant(HIDDEN_SESSION, "x", this.#now);
        if (word !== undefined) word.mustWin = false;
        return true;
      case "leases are lost":
        if (hold === undefined) return false;
        service.loseLeases();
        return true;
      case "an old lease comes back": {
        const { lastOfOurs } = service;
        if (lastOfOurs === undefined || service.ours !== undefined) return false;
        service.restore({ ...lastOfOurs, handedBack: false, isLate: true });
        return true;
      }
      case "the lease before comes back": {
        const { before } = service;
        if (before === undefined) return false;
        service.restore({ ...before, handedBack: false, isLate: true });
        if (word !== undefined && service.ours === undefined) word.mustWin = false;
        return true;
      }
      case "earlier process holds":
        if (hold !== undefined || service.isEarlierProcessLive) return false;
        service.grant(ME.session, "p0", this.#now);
        service.isEarlierProcessLive = true;
        if (word !== undefined) word.mustWin = false;
        return true;
      case "earlier process ends":
        if (!service.isEarlierProcessLive) return false;
        service.isEarlierProcessLive = false;
        return true;
      case "rights go":
      case "rights come":
        return this.#rights(event === "rights come");
      case "connection": {
        const { length } = calls.all;
        if (!this.#isDown) this.#actor.on({ kind: "down" });
        this.#connects();
        const isDue = !isEnding && judge.isLookDue(this.#now);
        judge.beats(this.#now);
        this.#actor.on({ kind: "up" });
        if (isDue && !judge.hasAskedSince(length)) {
          judge.fail("no look goes with the heartbeat of a new connection");
        }
        return true;
      }
      case "connection breaks":
        if (this.#isDown) return false;
        calls.connection += 1;
        judge.breaks();
        judge.upAt = Number.POSITIVE_INFINITY;
        this.#actor.on({ kind: "down" });
        return true;
      case "push": {
        const epoch = judge.believed;
        if (epoch === undefined || !judge.isWish || isEnding || this.#isDown) return false;
        const { length } = calls.all;
        this.#actor.on({ kind: "push", epoch });
        return calls.all.length !== length;
      }
      case "beat":
        return !isEnding && !this.#isDown && this.#beat();
      case "time": {
        const at = this.#next();
        if (at === undefined) return false;
        this.#advance(Math.max(at, this.#now));
        return true;
      }
      case "a second":
        this.#advance(this.#now + 1_000);
        return true;
      case "the last share":
        if (this.#until === undefined || this.#now >= this.#until.receipts) return false;
        this.#advance(this.#until.receipts + 10);
        return this.#overAt === undefined;
      case "claim told to wait long":
        return this.#putOff("claim", LONGEST_NAMED_MS);
      case "release told to wait long":
        return this.#putOff("release", LONGEST_NAMED_MS);
      case "release told to wait long and carried out": {
        const flight = calls.first("release");
        if (flight === undefined || flight.isServed) return false;
        this.#answerTo(flight);
        return this.#putOff("release", LONGEST_NAMED_MS);
      }
      case "read told to wait for a holder in doubt": {
        const epoch = service.holdAt(this.#now)?.epoch;
        return epoch !== undefined && service.isAllowed && this.#putOff("read", NAMED_MS, epoch);
      }
      case "claim refused in its own name": {
        const flight = calls.first("claim");
        if (flight === undefined || flight.isServed || !flight.isAllowed) return false;
        flight.served = { result: "refused", reason: "held_by_other", holder: HOLDS_IT };
        this.#deliver(flight);
        return true;
      }
      case "claim refused without a name": {
        const flight = calls.first("claim");
        if (flight === undefined || flight.isServed || !flight.isAllowed) return false;
        const { request } = flight;
        if (request.verb !== "claim") return false;
        const other = service.refuses(request.request, this.#now);
        if (other === undefined || other.session === ME.session) return false;
        flight.served = { result: "refused", reason: "held_by_other" };
        this.#deliver(flight);
        return true;
      }
      case "old claim arrives": {
        const flight = calls.oldClaim();
        if (flight === undefined) return false;
        this.#serve(flight);
        return true;
      }
      case "old claim answers": {
        const { connection } = calls;
        const flight = calls
          .of("claim")
          .find((claim) => claim.isServed && !claim.isLost && claim.connection === connection);
        if (flight === undefined || flight.isOpen) return false;
        this.#deliver(flight);
        return true;
      }
      case "claim newest arrives":
      case "read newest arrives": {
        const verb = event === "claim newest arrives" ? "claim" : "read";
        const flight = calls.newest(verb);
        if (flight === undefined || flight.isServed || flight === calls.first(verb)) return false;
        this.#serve(flight);
        return true;
      }
      case "claim arrives again": {
        const flight = calls.of("claim").find((claim) => claim.isServed && !claim.isPutOff);
        if (flight && flight.sentAt + ARRIVES_AT_LAST_MS <= this.#now) return false;
        if (flight === undefined || service.ours !== undefined) return false;
        service.answer(flight.request, flight.isAllowed, this.#now, true);
        judge.isDoubled = true;
        return true;
      }
      case "pages are slow":
        if (this.#arePagesSlow) return false;
        this.#arePagesSlow = true;
        return true;
      case "a page comes": {
        const page = calls.first("catchup");
        if (page === undefined) return false;
        this.#deliver(page);
        return true;
      }
      case "a quarter of an hour":
        if (isEnding || this.#isDown) return false;
        this.#run(LOOKS_ARE_OVER_MS);
        return true;
      case "a slow look": {
        const at = Math.max(judge.slowLookAt, this.#now);
        if (isEnding || this.#isDown || !Number.isFinite(at)) return false;
        this.#advance(at);
        return this.#beat();
      }
      default:
        return this.#playCall(event);
    }
  }

  #playCall(event: string): boolean {
    const verb = VERBS.find((name) => event.startsWith(`${name} `));
    if (verb === undefined) throw new Error(`no event is ${event}`);
    const isNewest = event.endsWith(" newest served");
    const flight = isNewest ? this.calls.newest(verb) : this.calls.first(verb);
    if (flight === undefined) return false;
    switch (event.slice(verb.length + 1)) {
      case "arrives":
        if (flight.isServed) return false;
        this.#serve(flight);
        return true;
      case "served":
      case "newest served":
        this.#deliver(flight);
        return true;
      case "lost":
        if (flight.isServed) return false;
        Object.assign(flight, { isServed: true, isLost: true, isSettled: verb === "read" });
        return true;
      case "answer lost":
        this.#serve(flight);
        flight.isLost = true;
        return true;
      case "told to wait":
        return this.#putOff(verb, NAMED_MS);
      default:
        throw new Error(`no event is ${event}`);
    }
  }

  #rights(isAllowed: boolean): boolean {
    const { service, judge } = this;
    if (service.isAllowed === isAllowed) return false;
    service.isAllowed = isAllowed;
    judge.isRefused = false;
    judge.refusedAt = undefined;
    judge.rightsAt = this.#now;
    const { word } = judge;
    if (judge.isLetGo && (word?.kind === "release" || word?.kind === "hand_back")) {
      judge.mode = word.kind;
    }
    if (word !== undefined) word.mustWin = false;
    const isEnding = this.#until !== undefined;
    if (isAllowed && !isEnding && judge.isWish && judge.told?.kind === "not-allowed") {
      judge.word = {
        kind: "want",
        seen: undefined,
        at: this.#now,
        mustWin: false,
        isEnded: false,
        isLeftToKnown: false,
        isHeldOpen: false,
        wasGranted: false,
        goesOn: false,
        isByForce: false,
        isForced: false,
        mustLook: false,
        claims: 0,
        looks: 0,
        freeEpoch: undefined,
      };
    }
    this.#connects();
    this.checks.moves();
    judge.beats(this.#now);
    this.#actor.on({ kind: "rights" });
    return true;
  }

  get #isDown(): boolean {
    return this.judge.upAt === Number.POSITIVE_INFINITY;
  }

  #connects(): void {
    this.judge.moves += 1;
    this.judge.breaks();
    this.calls.connection += 1;
    this.judge.upAt = this.#now;
  }

  #beat(): boolean {
    const { length } = this.calls.all;
    const isDue = this.judge.isLookDue(this.#now);
    const isClaimDue = this.judge.isClaimDue(this.#now);
    this.judge.moves += 1;
    this.judge.beats(this.#now);
    this.#actor.on({ kind: "beat" });
    if (isDue && !this.judge.hasAskedSince(length)) {
      this.judge.fail("no look goes with the heartbeat");
    }
    if (isClaimDue && !this.calls.of("claim").some(({ id }) => id > length)) {
      this.judge.fail("no claim goes with the heartbeat after new rights");
    }
    return true;
  }

  #next(): number | undefined {
    const bounds = this.#overAt === undefined ? this.#until : undefined;
    const due = [this.#timer?.at, bounds?.last].filter(
      (at) => at !== undefined && (at > this.#now || at === this.#timer?.at)
    ) as number[];
    return due.length === 0 ? undefined : Math.min(...due);
  }

  #advance(to: number): void {
    let steps = 0;
    for (;;) {
      const due = this.#next();
      const isLast = due === undefined || due > to;
      const at = isLast ? to : Math.max(due, this.#now);
      this.judge.passes(this.#now, at);
      this.checks.passes(this.#now, at);
      steps = at === this.#now ? steps + 1 : 0;
      if (steps > MOST_STEPS_AT_ONCE) {
        this.judge.fail("the library does not come to rest");
        this.#overAt = at;
        return;
      }
      this.#now = at;
      const timer = this.#timer;
      if (timer !== undefined && timer.at <= at) {
        this.#timer = undefined;
        timer.run();
      }
      this.#settlesAll();
      if (isLast || this.#overAt !== undefined) return;
    }
  }

  #run(ms: number, answered?: Set<string>): "played" | "played before" {
    const { calls } = this;
    this.#arePagesSlow = false;
    const until = this.#now + ms;
    let beatAt = this.#now + HEARTBEAT_MS;
    let isAnswered = false;
    for (let turn = 0; turn < 600 && this.#overAt === undefined; turn += 1) {
      if (calls.all.length >= MOST_CALLS) {
        this.judge.fail("calls go round without a pause");
        return "played";
      }
      const open = calls.all.find((flight) => calls.isHere(flight) && !flight.isLost);
      if (open !== undefined) {
        this.#deliver(open);
        continue;
      }
      const late = calls.of("claim").filter((claim) => calls.isOnItsWay(claim));
      const [first] = late;
      if (first !== undefined && first.sentAt + ARRIVES_AT_LAST_MS <= this.#now) {
        this.#serve(first);
        continue;
      }
      if (!isAnswered && answered !== undefined) {
        isAnswered = true;
        const state = this.key(1);
        if (answered.has(state)) return "played before";
        answered.add(state);
      }
      const arrivals = late.map(({ sentAt }) => sentAt + ARRIVES_AT_LAST_MS);
      const at = Math.min(this.#next() ?? until, beatAt, ...arrivals, until);
      if (at >= until && this.#until === undefined) return "played";
      this.#advance(Math.max(at, this.#now));
      if (this.#now < beatAt || this.#overAt !== undefined) continue;
      beatAt += HEARTBEAT_MS;
      this.play("beat");
      this.play("push");
    }
    return "played";
  }

  #judgeEnd(overAt: number): void {
    const end = this.#until;
    const rolesBy = end && Math.max(end.receipts, (this.judge.upAt + end.last) / 2);
    if (rolesBy !== undefined && overAt > rolesBy) {
      this.judge.fail("the roles use up the time that the end of the presence keeps for itself");
    }
    for (const flight of this.calls.of("claim")) {
      if (this.calls.isOnItsWay(flight) && this.judge.isYoung(flight, overAt)) this.#serve(flight);
    }
    this.judge.ended(overAt, this.#until !== undefined && overAt < this.#until.receipts);
  }

  key(grain = 100): string {
    const { service, judge, calls } = this;
    const { inputs: _, ...role } = this.#actor.role;
    const flights = calls.all
      .filter(
        (flight) =>
          calls.isHere(flight) || (asksWho(flight) && calls.isOnItsWay(flight) && !flight.isLost)
      )
      .map((flight) => ({
        ...flight,
        id: undefined,
        call: calls.isHere(flight),
        connection: undefined,
        word: judge.words - flight.word,
        epoch: epochOf(flight),
      }));
    const { words, moves, look, handedOver, refusedAt, readMoves, lastRead, askedAfter } = judge;
    const reads = calls.of("read").filter((read) => calls.isHere(read));
    const sinceReads = reads.map(({ id }) => [moves - (readMoves.get(id) ?? 0), id === lastRead]);
    const isStill = look !== undefined && look.moves === moves && look.at === this.#now;
    const goesBy = handedOver && [handedOver.mode, handedOver.word > (refusedAt ?? words)];
    const counts = {
      words: undefined,
      moves: undefined,
      reads: undefined,
      refusedAt: refusedAt === undefined,
      readMoves: sinceReads,
      lastRead: undefined,
      unnamed: undefined,
      askedAfter: askedAfter !== undefined && reads.map(({ id }) => id > askedAfter),
    };
    const facts = { ...judge, ...counts, faults: undefined, look: isStill, handedOver: goesBy };
    const question = judge.question && {
      ...judge.question,
      ask: undefined,
      reads: judge.reads - judge.question.reads,
    };
    const state = [
      role,
      flights,
      service,
      service.hold,
      facts,
      this.checks,
      this.checks.losses,
      question,
      this.#inside,
      this.#until,
      this.#arePagesSlow,
      service.lastOfOurs?.epoch,
      grain === 1 ? service.past : undefined,
    ];
    return JSON.stringify([...state, this.#overAt, calls.busyUntil()], (name, value) =>
      this.#plain(name, value, role.calls, grain)
    );
  }

  #plain(name: string, value: unknown, calls: number, grain: number): unknown {
    if (typeof value === "bigint") {
      return value > 1_000_000n ? `e${value - this.service.epoch}` : `n${value}`;
    }
    if (typeof value === "number") {
      if (name === "call" || name === "calls" || name === "ask") return calls - value;
      if (value <= START_MS / 2) return Number.isFinite(value) ? value : String(value);
      return `t${Math.max(-900, (Math.round((value - this.#now) / grain) * grain) / 1000)}`;
    }
    if (value instanceof Map) return [...value];
    if (value instanceof Set) return [...value];
    return typeof value === "function" ? undefined : value;
  }
}
