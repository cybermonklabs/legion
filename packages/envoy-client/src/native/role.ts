import type { Envelope } from "@legion/contracts";
import type {
  RoleCatchupAnswer,
  RoleCatchupRequest,
  RoleClaimAnswer,
  RoleClaimRequest,
  RoleEndAnswer,
  RoleLeaseRead,
  RoleLeaseReadRequest,
  RoleMailCopy,
  RoleReceiptRequest,
  RoleRefuseRequest,
  RoleReleaseMode,
  RoleReleaseRequest,
} from "@legion/contracts/envoy-native";
import {
  type CopyReading,
  cut,
  drop,
  ended,
  giveNext,
  type HandOver,
  hold,
  lose,
  newHandOver,
  pushed,
  readWanted,
  repeatRead,
  startRead,
  takeAnswer,
  takeFailure,
  takePage,
} from "./hand-over";
import type { HostWord, RoleItem, RoleNotice } from "./host";
import {
  asked,
  awaited,
  type Beside,
  canStillHold,
  canStillSend,
  claimAgain,
  claimAnswered,
  closing,
  concluded,
  connected,
  cutOff,
  type Definite,
  epochInUse,
  epochOf,
  giveUp,
  hasHeardHeld,
  heartbeat,
  isClaimPaused,
  isGivenBack,
  isLeaving,
  isReleasing,
  isStaying,
  isWanted,
  type Lease,
  type LeaseCall,
  type LeaseChange,
  type LeaseVerb,
  newLease,
  nextCall,
  notAllowed,
  openCalls as openLeaseCalls,
  putOff,
  type RoleHolder,
  readAnswered,
  released,
  rightsChanged,
  sent,
  standsSince,
  superseded,
  take,
  unasked,
  verbOf,
  waitedFrom,
  want,
} from "./lease";
import { hostIsDone, hostSince, refusedSince } from "./row";
import { type Standstill as Still, type Watched, watch } from "./standstill";
import {
  ask,
  hurried,
  isDue,
  NO_STREAK,
  pause,
  recall,
  type Streak,
  startAgain,
  streakAt,
  streakPause,
  type Wait,
} from "./wait";

export const END_MS = 10_000;

const ENDS_FIRST_MS = 5_000;
const HOLDER_MS = 5_000;
const ASKS_AGAIN_MS = 1_000;
const LEAST_WAIT_MS = 1;
const NEVER_ENDS = Number.POSITIVE_INFINITY;

export type RoleRequest =
  | { readonly verb: "claim"; readonly request: RoleClaimRequest }
  | { readonly verb: "read"; readonly request: RoleLeaseReadRequest }
  | { readonly verb: "catchup"; readonly request: RoleCatchupRequest }
  | { readonly verb: "receipt"; readonly request: RoleReceiptRequest }
  | { readonly verb: "refuse"; readonly request: RoleRefuseRequest }
  | { readonly verb: "release"; readonly request: RoleReleaseRequest };

export type RoleAnswer = RoleClaimAnswer | RoleLeaseRead | RoleCatchupAnswer | RoleEndAnswer;

export interface EndTimes {
  readonly host: number;
  readonly receipts: number;
  readonly last: number;
  readonly askEvery: number;
}

/** @internal A replaced session waits for no open call of the host: what has no answer yet goes to the next session. */
export function endTimes(now: number, withinMs: number, isReplaced = false): EndTimes {
  const presence = Math.min(600, withinMs * 0.4);
  const receipts = Math.min(400, withinMs * 0.2);
  return {
    host: isReplaced ? now : now + withinMs - presence - receipts,
    receipts: now + withinMs - presence,
    last: now + withinMs,
    askEvery: Math.min(ASKS_AGAIN_MS, Math.max(LEAST_WAIT_MS, withinMs / 4)),
  };
}

export type RoleEvent =
  | { readonly kind: "want"; readonly previous?: string }
  | { readonly kind: "take"; readonly seen?: bigint }
  | { readonly kind: "let-go"; readonly mode: RoleReleaseMode }
  | { readonly kind: "who"; readonly ask: number }
  | { readonly kind: "word"; readonly call: number; readonly word: HostWord }
  | { readonly kind: "failure"; readonly call: number; readonly error: unknown }
  | { readonly kind: "answer"; readonly call: number; readonly answer: RoleAnswer }
  | { readonly kind: "push"; readonly epoch: bigint }
  | { readonly kind: "read-mail" | "beat" }
  | { readonly kind: "down" }
  | { readonly kind: "up" | "rights" }
  | { readonly kind: "no-rights" }
  | { readonly kind: "end" }
  | { readonly kind: "time"; readonly isStarting?: boolean };

export type RoleAct =
  | { readonly kind: "call"; readonly call: number; readonly request: RoleRequest }
  | {
      readonly kind: "give";
      readonly call: number;
      readonly item: RoleItem;
    }
  | { readonly kind: "failed"; readonly error: unknown }
  | { readonly kind: "tell"; readonly notice: RoleNotice }
  | {
      readonly kind: "holder";
      readonly ask: number;
      readonly answer: RoleHolder;
    }
  | {
      readonly kind: "line";
      readonly what: Standstill["what"];
      readonly since: number;
      readonly epoch: bigint | undefined;
      readonly moves: boolean;
    };

interface PageWait extends Wait {
  readonly isAnsweredInVain?: boolean;
}

interface Standstill extends Still {
  readonly what: "host" | "refused-gap" | "answer" | "page" | "no-page" | "pause" | "claim";
  readonly epoch: bigint | undefined;
}

export interface RoleInputs {
  readonly name: { readonly role: string; readonly project: string };
  readonly me: Lease["me"];
  readonly read: (mail: RoleMailCopy) => CopyReading;
  readonly shows: (envelope: Envelope) => boolean;
  readonly random: () => number;
  readonly end: () => EndTimes | undefined;
}

interface Question {
  readonly ask: number;
  readonly by: number;
  readonly after: number;
}

export interface Role {
  readonly inputs: RoleInputs;
  readonly up: boolean;
  readonly barred: boolean;
  readonly lease: Lease;
  readonly mail: HandOver;
  readonly calls: number;
  readonly readWait: PageWait | undefined;
  readonly lastRead: { readonly call: number; readonly epoch: bigint } | undefined;
  readonly after: bigint;
  readonly drops: Streak;
  readonly endWaits: ReadonlyMap<string, Wait>;
  readonly letGoBy: number;
  readonly letsGo: number;
  readonly hasLetGo: number;
  readonly backAt: number;
  readonly questions: readonly Question[];
  readonly offSince: number | undefined;
  readonly silent: Standstill | undefined;
  readonly stuckHost: Standstill | undefined;
  readonly lastEpoch: bigint | undefined;
  readonly untold: RoleNotice | undefined;
}

export interface RoleStep {
  readonly role: Role;
  readonly acts: readonly RoleAct[];
  readonly at?: number;
}

export function newRole(inputs: RoleInputs): Role {
  return {
    inputs,
    up: false,
    barred: false,
    lease: newLease(inputs.me),
    mail: newHandOver(),
    calls: 0,
    readWait: undefined,
    lastRead: undefined,
    after: 0n,
    drops: NO_STREAK,
    endWaits: new Map(),
    letGoBy: 0,
    letsGo: 0,
    hasLetGo: 0,
    backAt: Number.NEGATIVE_INFINITY,
    questions: [],
    offSince: undefined,
    silent: undefined,
    stuckHost: undefined,
    lastEpoch: undefined,
    untold: undefined,
  };
}

export function isMailClear({ mail, lease }: Role): boolean {
  return hostIsDone(mail) && (mail.endings.length === 0 || !canStillHold(lease));
}

export function hasEnded(role: Role, now: number, isCutOff: boolean): boolean {
  const { inputs, lease, mail } = role;
  const end = inputs.end();
  if (end === undefined || lease.endedAfter === undefined) return false;
  const isOver = isWanted(lease) || isGivenBack(lease);
  if (isOver && (isMailClear(role) || (now >= end.host && mail.endings.length === 0))) return true;
  return now >= receiptsBy(role, end) && !hasMoreToSay(role, now, isCutOff);
}

function receiptsBy({ backAt }: Role, { receipts, last }: EndTimes): number {
  return Math.max(receipts, (backAt + last) / 2);
}

function hasMoreToSay(role: Role, now: number, isCutOff: boolean): boolean {
  if (!role.up && !isCutOff) return false;
  const { lease, mail, endWaits, inputs } = role;
  const by = isCutOff ? (inputs.end()?.last ?? now) : now;
  const isUnsent =
    epochInUse(lease) !== undefined &&
    mail.endings.some(({ copy }) => {
      const wait = endWaits.get(copy);
      return wait === undefined || (wait.call === undefined && wait.until <= by);
    });
  return isUnsent || canStillSend(lease, now, beside(role), by);
}

function beside(role: Role): Beside {
  const { mail, letGoBy, backAt, inputs } = role;
  const isOwing = mail.endings.length > 0;
  const end = inputs.end();
  const host = end?.host ?? NEVER_ENDS;
  const receipts = end === undefined ? NEVER_ENDS : receiptsBy(role, end);
  const goesBy = Math.min(letGoBy, isOwing ? receipts : host);
  return {
    isClear: isMailClear(role),
    isOwing,
    lateAt: isOwing ? Math.max(goesBy, Math.min(backAt + ENDS_FIRST_MS, receipts)) : goesBy,
    ...(end && { askEvery: end.askEvery }),
  };
}

export function openCalls({ lease, readWait, lastRead, endWaits }: Role): ReadonlySet<number> {
  const waits = [readWait, lastRead, ...endWaits.values()];
  const calls = waits.map((wait) => wait?.call).filter((call) => call !== undefined);
  return new Set([...openLeaseCalls(lease), ...calls]);
}

export function step(role: Role, event: RoleEvent, now: number): RoleStep {
  const next = new Step(role, now);
  next.take(event);
  return next.finish();
}

class Step {
  #role: Role;
  #isTime = false;
  #isStarting = false;
  readonly #now: number;
  readonly #acts: RoleAct[] = [];
  readonly #due: number[] = [];

  constructor(role: Role, now: number) {
    this.#role = role;
    this.#now = now;
  }

  #set(change: Partial<Role>): void {
    this.#role = { ...this.#role, ...change };
  }

  take(event: RoleEvent): void {
    const now = this.#now;
    const isEnding = this.#role.inputs.end() !== undefined;
    if (isEnding && (event.kind === "end" || this.#role.lease.endedAfter === undefined)) {
      this.#closes();
    }
    const { lease, mail } = this.#role;
    switch (event.kind) {
      case "want":
      case "take":
        if (isEnding) break;
        if (!isWanted(lease)) this.#standsAnew();
        this.#set({ lease: this.#asked(event), untold: undefined });
        break;
      case "let-go":
        this.#endsStandstill();
        this.#set({
          lease: giveUp(this.#role.lease, now, event.mode),
          letGoBy: isReleasing(lease) ? this.#role.letGoBy : now + END_MS,
          letsGo: this.#role.letsGo + 1,
          untold: undefined,
        });
        this.#stopReading();
        break;
      case "who": {
        const { questions, calls } = this.#role;
        const question = { ask: event.ask, by: now + HOLDER_MS, after: calls };
        this.#set({ questions: [...questions, question], lease: asked(lease, calls, now) });
        break;
      }
      case "word": {
        const { state } = takeAnswer(mail, event.call, event.word, now);
        this.#set({ mail: state });
        break;
      }
      case "failure": {
        const { state, isNews } = takeFailure(mail, event.call, now);
        this.#set({ mail: state });
        if (isNews) this.#acts.push({ kind: "failed", error: event.error });
        break;
      }
      case "answer":
        this.#answered(event.call, event.answer);
        break;
      case "push":
        if (event.epoch === epochOf(lease)) this.#set({ mail: pushed(mail) });
        break;
      case "read-mail":
        this.#set({ mail: pushed(mail) });
        break;
      case "beat":
        this.#set({ lease: heartbeat(lease, now) });
        break;
      case "down":
        this.#set({ up: false });
        this.#recallAll();
        break;
      case "up":
        this.#comesBack();
        this.#set({ lease: connected(this.#role.lease, now), backAt: now });
        break;
      case "rights":
        this.#recallAll();
        this.#comesBack();
        this.#set({ lease: rightsChanged(this.#role.lease, now), backAt: now });
        break;
      case "no-rights":
        this.#set({ up: false, barred: true });
        this.#recallAll();
        break;
      case "end":
        break;
      case "time":
        this.#isTime = true;
        this.#isStarting = event.isStarting ?? false;
        if (this.#role.untold !== undefined) this.#tell(this.#role.untold);
        this.#set({ untold: undefined });
        return;
    }
  }

  #asked(event: Extract<RoleEvent, { kind: "want" | "take" }>): Lease {
    const { lease } = this.#role;
    if (event.kind === "want") return want(lease, this.#now, event.previous);
    return take(lease, this.#now, event.seen);
  }

  #endsStandstill(): void {
    const { silent } = this.#role;
    if (silent === undefined) return;
    this.#tell({ kind: "answers" });
    this.#acts.push({ kind: "line", ...silent, moves: true });
    this.#standsAnew();
  }

  #standsAnew(): void {
    const { lease } = this.#role;
    this.#set({ silent: undefined, offSince: undefined, lease: waitedFrom(lease, this.#now) });
    this.#startWaitsAgain();
  }

  #closes(): void {
    this.#set({ lease: closing(this.#role.lease, this.#now) });
    this.#stopReading();
    this.#hurryEndings();
  }

  #stopReading(): void {
    const { mail, readWait } = this.#role;
    this.#set({ mail: cut(mail), readWait: readWait && recall(readWait, this.#now) });
  }

  #hurryEndings(): void {
    const { endWaits } = this.#role;
    const now = this.#now;
    this.#set({
      endWaits: new Map([...endWaits].map(([copy, wait]) => [copy, hurried(wait, now)])),
    });
  }

  #recallAll(): void {
    this.#stopReading();
    this.#set({ lease: cutOff(this.#role.lease, this.#now), lastRead: undefined });
    this.#recallEndings();
  }

  #recallEndings(): void {
    const { endWaits } = this.#role;
    this.#set({
      endWaits: new Map([...endWaits].map(([copy, wait]) => [copy, recall(wait, this.#now)])),
    });
  }

  #comesBack(): void {
    const { barred, silent } = this.#role;
    this.#set({ up: true, barred: false, offSince: undefined });
    if (barred && silent === undefined) this.#standsAnew();
  }

  #startWaitsAgain(): void {
    const { readWait, endWaits } = this.#role;
    const now = this.#now;
    this.#set({
      readWait: readWait && startAgain(readWait, now),
      endWaits: new Map([...endWaits].map(([copy, wait]) => [copy, startAgain(wait, now)])),
    });
  }

  #changeLease({ lease, tell, mail: change }: LeaseChange): void {
    this.#set({ lease });
    const [notice, untold] = tell;
    if (notice !== undefined) {
      this.#tell(notice);
      this.#set({ untold });
      if (notice.kind === "lost" || notice.kind === "not-allowed") this.#endsStandstill();
    }
    const { mail, lastEpoch } = this.#role;
    const epoch = epochInUse(lease);
    if (epoch !== undefined) {
      if (!mail.held || epoch !== lastEpoch) this.#holds(epoch);
    } else if (change === "drop") this.#loses(drop);
    else if (mail.held && (change === "lose" || lease.isRefused || !isWanted(lease))) {
      this.#loses(lose);
    }
  }

  #holds(epoch: bigint): void {
    this.#stopReading();
    this.#recallEndings();
    if (!this.#role.mail.held) this.#startWaitsAgain();
    this.#set({
      lastEpoch: epoch,
      mail: hold(this.#role.mail),
      letGoBy: this.#now + END_MS,
    });
  }

  #loses(change: (mail: HandOver) => HandOver): void {
    this.#stopReading();
    this.#recallEndings();
    const { mail, endWaits } = this.#role;
    const paused = [...endWaits].filter(([, wait]) => wait.until > this.#now);
    this.#set({ mail: change(mail), endWaits: new Map(paused) });
  }

  #tell(notice: RoleNotice): void {
    this.#acts.push({ kind: "tell", notice });
  }

  #answered(call: number, answer: RoleAnswer): void {
    const { readWait, lastRead, endWaits, lease, inputs } = this.#role;
    if (lastRead?.call === call) this.#set({ lastRead: undefined });
    const verb = verbOf(lease, call);
    if (verb !== undefined) {
      this.#leaseAnswered(verb, call, answer);
      return;
    }
    if (readWait?.call === call) {
      this.#pageAnswered(call, readWait, answer as RoleCatchupAnswer);
      return;
    }
    for (const [copy, wait] of endWaits) {
      if (wait.call === call) {
        this.#endAnswered(call, copy, wait, answer as RoleEndAnswer);
        return;
      }
    }
    if (lastRead?.call !== call) return;
    if (answer.result === "unavailable") {
      const wait = pause(answer.retry_after_ms, this.#now, inputs.random, readWait);
      this.#set({ readWait: wait });
      return;
    }
    if (lastRead.epoch !== epochOf(lease)) return;
    if (answer.result === "not_allowed") {
      this.#changeLease(notAllowed(lease, call, this.#now, inputs.random));
    } else if (answer.result === "superseded" || answer.result === "claim_again") {
      this.#epochEnded(call, answer.result);
    }
  }

  #leaseAnswered(verb: LeaseVerb, call: number, answer: RoleAnswer): void {
    const now = this.#now;
    const { lease } = this.#role;
    const { random } = this.#role.inputs;
    if (answer.result === "unavailable") {
      const holder_epoch = "holder_epoch" in answer ? answer.holder_epoch : undefined;
      if (holder_epoch !== undefined)
        this.#reply(({ after }) => call > after, { ...answer, holder_epoch });
      this.#set({ lease: putOff(lease, call, answer, now, random) });
      return;
    }
    switch (verb) {
      case "claim":
        this.#changeLease(
          claimAnswered(lease, call, answer as Definite<RoleClaimAnswer>, now, random)
        );
        break;
      case "read": {
        const read = answer as Definite<RoleLeaseRead>;
        this.#reply(({ after }) => call > after, read);
        this.#changeLease(readAnswered(lease, call, read, now, random));
        break;
      }
      case "release":
        this.#changeLease(released(lease, call, answer as Definite<RoleEndAnswer>, now, random));
        break;
    }
  }

  #reply(which: (question: Question) => boolean, answer: RoleHolder) {
    const { questions } = this.#role;
    for (const question of questions) {
      if (which(question)) this.#acts.push({ kind: "holder", ask: question.ask, answer });
    }
    this.#set({ questions: questions.filter((question) => !which(question)) });
  }

  #pageAnswered(call: number, wait: Wait, answer: RoleCatchupAnswer): void {
    const now = this.#now;
    const { lease, mail, after, inputs } = this.#role;
    if (answer.result === "page" && answer.more && answer.next <= after) return;
    if (answer.result === "unavailable") {
      this.#set({ readWait: pause(answer.retry_after_ms, now, inputs.random, wait) });
      return;
    }
    if (answer.result === "page") {
      this.#set({ readWait: undefined });
      const { state, newer, isDropped } = takePage(mail, after, answer, inputs.read);
      this.#set({ mail: state });
      if (isDropped) this.#startsOver();
      for (const told of newer) this.#tell({ kind: "newer", ...told });
      return;
    }
    const missingSince = NEVER_ENDS;
    this.#set({ readWait: { ...recall(wait, now), missingSince, isAnsweredInVain: true } });
    if (answer.result === "not_allowed") {
      this.#changeLease(notAllowed(lease, call, now, inputs.random));
      return;
    }
    this.#epochEnded(call, answer.result);
  }

  #startsOver(): void {
    const now = this.#now;
    const { drops, inputs } = this.#role;
    const streak = streakAt(drops, now);
    const until = now + streakPause(streak, inputs.random);
    this.#set({
      drops: { length: streak.length + 1, at: until },
      readWait: { since: now, missingSince: until, tries: 0, until },
    });
  }

  #endAnswered(call: number, copy: string, wait: Wait, answer: RoleEndAnswer): void {
    const endWaits = new Map(this.#role.endWaits);
    if (answer.result === "unavailable") {
      const { random } = this.#role.inputs;
      endWaits.set(copy, pause(answer.retry_after_ms, this.#now, random, wait));
      this.#set({ endWaits });
      return;
    }
    endWaits.delete(copy);
    this.#set({ endWaits });
    if (answer.result === "done") {
      this.#set({ mail: ended(this.#role.mail, copy) });
      return;
    }
    this.#epochEnded(call, answer.result);
  }

  #epochEnded(call: number, result: "claim_again" | "superseded"): void {
    const { lease, inputs } = this.#role;
    const end = result === "superseded" ? superseded : claimAgain;
    this.#changeLease(end(lease, call, this.#now, inputs.random));
  }

  finish(): RoleStep {
    const { lease, inputs } = this.#role;
    if (this.#isTime) this.#changeLease(concluded(lease, this.#now, inputs.random));
    if (isGivenBack(this.#role.lease)) this.#set({ hasLetGo: this.#role.letsGo });
    this.#reply(({ by }) => by <= this.#now, "not-known");
    const isForgotten = this.#role.questions.length === 0 && !isWanted(this.#role.lease);
    if (isForgotten) this.#set({ lease: unasked(this.#role.lease) });
    if (this.#isTime && !this.#speaks()) this.#moves();
    else this.#due.push(this.#now);
    const { questions } = this.#role;
    for (const { by } of questions) this.#due.push(by);
    const end = this.#role.inputs.end();
    if (end !== undefined) {
      const bounds = [end.host, receiptsBy(this.#role, end)];
      this.#due.push(...bounds.filter((at) => at > this.#now));
    }
    const at = this.#due.length === 0 ? {} : { at: Math.min(...this.#due) };
    return { role: this.#role, acts: this.#acts, ...at };
  }

  #speaks(): boolean {
    return this.#acts.some(({ kind }) => kind === "tell");
  }

  #moves(): void {
    const isGoing = isLeaving(this.#role.lease);
    if (isGoing) this.#callEndings();
    this.#callLease();
    this.#callRead();
    if (!isGoing) this.#callEndings();
    this.#watch();
    if (this.#acts.length > 0) this.#due.push(this.#now);
    else this.#give();
  }

  #canGo(wait: Wait | undefined): boolean {
    if (wait === undefined || isDue(wait, this.#now)) return true;
    this.#due.push(wait.until);
    return false;
  }

  #call(request: RoleRequest): number {
    const call = this.#role.calls + 1;
    this.#set({ calls: call });
    this.#acts.push({ kind: "call", call, request });
    return call;
  }

  #send(request: RoleRequest, before: Wait | undefined): Wait {
    const call = this.#call(request);
    const wait = ask(call, this.#now, this.#role.inputs.random, before);
    this.#due.push(wait.until);
    return wait;
  }

  #callLease(): void {
    const { up, inputs } = this.#role;
    const besideLease = beside(this.#role);
    for (;;) {
      const { call, at, due } = nextCall(this.#role.lease, this.#now, besideLease);
      const lease = awaited(this.#role.lease, due, this.#now);
      this.#set({ lease });
      if (at !== undefined) this.#due.push(at);
      if (!up) this.#isCutOff(due.size > 0 || (isWanted(lease) && !lease.isRefused));
      if (call === undefined || !up) return;
      const number = this.#call(this.#leaseRequest(call));
      this.#set({ lease: sent(lease, call, number, this.#now, inputs.random) });
    }
  }

  #isCutOff(isWaiting: boolean): void {
    this.#set({ offSince: isWaiting ? (this.#role.offSince ?? this.#now) : undefined });
  }

  #leaseRequest(call: LeaseCall): RoleRequest {
    const { name, me } = this.#role.inputs;
    switch (call.verb) {
      case "claim":
        return {
          verb: "claim",
          request: {
            ...name,
            client_instance_id: me.process,
            mode: call.mode,
            ...(call.previous === undefined ? {} : { previous_session_id: call.previous }),
            ...(call.seen === undefined ? {} : { if_epoch: call.seen }),
          },
        };
      case "read":
        return { verb: "read", request: name };
      case "release":
        return {
          verb: "release",
          request: { ...name, holder_epoch: call.epoch, mode: call.mode },
        };
    }
  }

  #epoch(): bigint | undefined {
    const { up, lease } = this.#role;
    return up ? epochInUse(lease) : undefined;
  }

  #goesOn(): boolean {
    const { lease } = this.#role;
    return lease.endedAfter === undefined && isStaying(lease) && hasHeardHeld(lease);
  }

  #callRead(): void {
    const { mail, readWait } = this.#role;
    const epoch = this.#epoch();
    if (epoch === undefined || !this.#goesOn()) return;
    if (!mail.reading && readWanted(mail) === undefined) return;
    if (!this.#canGo(readWait)) return;
    if (mail.reading) this.#set({ mail: repeatRead(mail, this.#role.after) });
    else {
      const { state, after } = startRead(mail);
      this.#set({ mail: state, after });
    }
    const request = { ...this.#role.inputs.name, holder_epoch: epoch, after: this.#role.after };
    const sent = this.#send({ verb: "catchup", request }, readWait);
    const { isAnsweredInVain = false } = readWait ?? {};
    const missingSince = Math.min(sent.missingSince, this.#now);
    const lastRead = { call: this.#role.calls, epoch };
    this.#set({ readWait: { ...sent, missingSince, isAnsweredInVain }, lastRead });
  }

  #callEndings(): void {
    const epoch = this.#epoch();
    if (epoch === undefined) return;
    const endWaits = new Map(this.#role.endWaits);
    for (const end of this.#role.mail.endings) {
      const wait = endWaits.get(end.copy);
      if (!this.#canGo(wait)) continue;
      const request = {
        ...this.#role.inputs.name,
        holder_epoch: epoch,
        copy: end.copy,
        seq: end.seq,
      };
      const next: RoleRequest =
        end.kind === "receipt"
          ? { verb: "receipt", request }
          : { verb: "refuse", request: { ...request, reason: end.reason } };
      endWaits.set(end.copy, this.#send(next, wait));
    }
    this.#set({ endWaits });
  }

  #give(): void {
    if (!this.#goesOn()) return;
    const { state, give, at } = giveNext(this.#role.mail, this.#now);
    if (give !== undefined && this.#isStarting) return;
    this.#set({ mail: state });
    if (at !== undefined) this.#due.push(at);
    if (give === undefined) return;
    const { item } = give;
    if (item.kind !== "copy" || item.mail.repeat || this.#role.inputs.shows(item.envelope))
      this.#acts.push({ kind: "give", ...give });
    else this.#set({ mail: takeAnswer(state, give.call, "never", this.#now).state });
    this.#due.push(this.#now);
  }

  #watch(): void {
    const { barred, lease, silent, stuckHost, mail, lastEpoch: epoch } = this.#role;
    if (!barred && lease.endedAfter === undefined) {
      const watched = watch(silent, this.#serviceWaits(), this.#now);
      if (watched.news?.kind === "moves") this.#tell({ kind: "answers" });
      else if (watched.news?.kind === "stands") {
        const { since } = watched.news.of;
        this.#tell({ kind: "silent", since });
        this.#set({ lease: standsSince(lease, since) });
      }
      this.#watched(watched);
      this.#set({ silent: watched.still });
    }
    const watched = watch<Standstill>(
      stuckHost,
      [
        { what: "refused-gap", since: refusedSince(mail) ?? NEVER_ENDS, epoch },
        { what: "host", since: hostSince(mail) ?? NEVER_ENDS, epoch },
      ],
      this.#now,
      ({ what }) => what === "refused-gap"
    );
    this.#watched(watched);
    this.#set({ stuckHost: watched.still });
  }

  #watched({ at, news }: Watched<Standstill>): void {
    if (at !== undefined) this.#due.push(at);
    if (news !== undefined)
      this.#acts.push({ kind: "line", ...news.of, moves: news.kind === "moves" });
  }

  #serviceWaits(): readonly Standstill[] {
    const { lease, readWait, endWaits, mail, offSince, silent } = this.#role;
    const epoch = epochOf(lease);
    const ends = mail.endings.map(({ copy }) => endWaits.get(copy));
    const waits = [...Object.values(lease.waits), ...(mail.held ? [readWait, ...ends] : [])].filter(
      (wait) => wait !== undefined
    );
    const off = offSince === undefined ? [] : [offSince];
    const missingSince = Math.min(...off, ...waits.map((wait) => wait.missingSince));
    const isPage = mail.held && readWait?.missingSince === missingSince;
    const isTold = silent?.what === "answer" || silent?.what === "page";
    const isInVain = mail.held && readWait?.isAnsweredInVain;
    const { stillSince = NEVER_ENDS } = lease;
    const claim = stillSince === NEVER_ENDS ? undefined : lease.waits.claim;
    const page = isInVain ? readWait : undefined;
    const others = waits.filter((wait) => wait !== page && wait !== claim);
    const stands = isClaimPaused(lease, this.#now) ? "pause" : "claim";
    const isWarned = silent !== undefined && !isTold;
    return [
      { what: isTold ? silent.what : isPage ? "page" : "answer", since: missingSince, epoch },
      {
        what: isWarned ? silent.what : "pause",
        since: Math.min(...off, ...others.map(({ since }) => since)),
        epoch,
      },
      {
        what: isWarned ? silent.what : page === undefined ? stands : "no-page",
        since: page?.since ?? stillSince,
        epoch,
      },
    ];
  }
}
