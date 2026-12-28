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
  ended,
  giveNext,
  type HandOver,
  hold,
  hostIsDone,
  hostSince,
  lose,
  newHandOver,
  pushed,
  readWanted,
  refusedGapSince,
  repeatRead,
  startRead,
  takeAnswer,
  takeFailure,
  takePage,
} from "./hand-over";
import type { RoleItem, RoleNotice, RoleWord } from "./host";
import {
  again,
  claimAgain,
  claimAnswered,
  claimsOnceConnected,
  connected,
  type Definite,
  giveUp,
  heartbeat,
  holderBy,
  isGone,
  kept,
  type Lease,
  type LeaseCall,
  type LeaseChange,
  mayClaim,
  newLease,
  nextCall,
  notAllowed,
  readAnswered,
  released,
  rightsChanged,
  sent,
  superseded,
  take,
  want,
} from "./lease";
import { ask, isDue, pause, REPEAT_FIRST_MS, recall, startAgain, type Wait } from "./wait";

export const END_MS = 10_000;

const ENDS_FIRST_MS = 5_000;
const HOLDER_MS = 5_000;
const SILENT_MS = 2 * 60_000;

export type RoleRequest =
  | { readonly verb: "claim"; readonly request: RoleClaimRequest }
  | { readonly verb: "read"; readonly request: RoleLeaseReadRequest }
  | { readonly verb: "catchup"; readonly request: RoleCatchupRequest }
  | { readonly verb: "receipt"; readonly request: RoleReceiptRequest }
  | { readonly verb: "refuse"; readonly request: RoleRefuseRequest }
  | { readonly verb: "release"; readonly request: RoleReleaseRequest };

export type RoleAnswer = RoleClaimAnswer | RoleLeaseRead | RoleCatchupAnswer | RoleEndAnswer;

export type RoleEvent =
  | { readonly kind: "want"; readonly previous?: string }
  | { readonly kind: "take"; readonly seen?: bigint }
  | { readonly kind: "let-go"; readonly mode: RoleReleaseMode }
  | { readonly kind: "who"; readonly ask: number }
  | { readonly kind: "word"; readonly call: number; readonly word: RoleWord }
  | { readonly kind: "failure"; readonly call: number; readonly error: unknown }
  | { readonly kind: "answer"; readonly call: number; readonly answer: RoleAnswer }
  | { readonly kind: "push"; readonly epoch: bigint }
  | { readonly kind: "beat" }
  | { readonly kind: "down" }
  | { readonly kind: "up" | "rights"; readonly beat?: boolean }
  | { readonly kind: "no-rights" }
  | { readonly kind: "end" }
  | { readonly kind: "time" };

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
      readonly answer: Definite<RoleLeaseRead> | "not-known";
    }
  | {
      readonly kind: "line";
      readonly what: Standstill["what"];
      readonly since: number;
      readonly moves: boolean;
    };

interface Standstill {
  readonly what: "host" | "refused-gap" | "answer" | "pause";
  readonly since: number;
}

export interface RoleInputs {
  readonly name: { readonly role: string; readonly project: string };
  readonly me: Lease["me"];
  readonly read: (mail: RoleMailCopy) => CopyReading;
  readonly random: () => number;
}

interface Question {
  readonly ask: number;
  readonly by: number;
  readonly asked: boolean;
}

export interface Role {
  readonly inputs: RoleInputs;
  readonly up: boolean;
  readonly barred: boolean;
  readonly ending: boolean;
  readonly lease: Lease;
  readonly mail: HandOver;
  readonly calls: number;
  readonly leaseWait: Wait | undefined;
  readonly leaseRest: number;
  readonly releaseRest: number;
  readonly releaseTries: { readonly epoch: bigint; readonly unanswered: number } | undefined;
  readonly readWait: Wait | undefined;
  readonly lastRead: { readonly call: number; readonly epoch: bigint } | undefined;
  readonly after: bigint;
  readonly endWaits: ReadonlyMap<string, Wait>;
  readonly letGoBy: number;
  readonly letsGo: number;
  readonly hasLetGo: number;
  readonly endsBy: number;
  readonly questions: readonly Question[];
  readonly silent: Standstill | undefined;
  readonly stuckHost: Standstill | undefined;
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
    ending: false,
    lease: newLease(inputs.me),
    mail: newHandOver(),
    calls: 0,
    leaseWait: undefined,
    leaseRest: 0,
    releaseRest: 0,
    releaseTries: undefined,
    readWait: undefined,
    lastRead: undefined,
    after: 0n,
    endWaits: new Map(),
    letGoBy: 0,
    letsGo: 0,
    hasLetGo: 0,
    endsBy: 0,
    questions: [],
    silent: undefined,
    stuckHost: undefined,
  };
}

export function isSettled({ mail }: Role): boolean {
  return hostIsDone(mail) && mail.endings.length === 0;
}

export function openCalls({ leaseWait, readWait, lastRead, endWaits }: Role): ReadonlySet<number> {
  const calls = [leaseWait, readWait, lastRead, ...endWaits.values()].map((wait) => wait?.call);
  return new Set(calls.filter((call) => call !== undefined));
}

export function step(role: Role, event: RoleEvent, now: number): RoleStep {
  const next = new Step(role, now);
  next.take(event);
  return next.finish();
}

class Step {
  #role: Role;
  #isTime = false;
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
    const { lease, mail } = this.#role;
    const beaten = (isDue = false) => (isDue ? heartbeat(lease, now) : lease);
    switch (event.kind) {
      case "want":
        this.#set({ lease: want(lease, now, event.previous) });
        break;
      case "take":
        this.#set({ lease: take(lease, event.seen) });
        break;
      case "let-go":
        this.#set({ letGoBy: now + END_MS, letsGo: this.#role.letsGo + 1 });
        this.#setLease(giveUp(lease, event.mode));
        this.#stopReading();
        break;
      case "who":
        this.#set({
          questions: [
            ...this.#role.questions,
            { ask: event.ask, by: now + HOLDER_MS, asked: false },
          ],
        });
        break;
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
        if (event.epoch === lease.epoch) this.#set({ mail: pushed(mail) });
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
        this.#set({ up: true, barred: false, lease: connected(beaten(event.beat), now) });
        this.#set({ endsBy: now + ENDS_FIRST_MS });
        break;
      case "rights":
        this.#comesBack();
        this.#set({ up: true, barred: false, lease: rightsChanged(beaten(event.beat), now) });
        this.#set({ endsBy: now + ENDS_FIRST_MS });
        this.#recallAll();
        break;
      case "no-rights":
        this.#set({ up: false, barred: true });
        this.#recallAll();
        break;
      case "end":
        this.#set({ ending: true });
        this.#stopReading();
        break;
      case "time":
        this.#isTime = true;
        return;
    }
  }

  #stopReading(): void {
    const { mail, readWait } = this.#role;
    this.#set({ mail: cut(mail), readWait: readWait && recall(readWait, this.#now) });
  }

  #recallAll(): void {
    this.#stopReading();
    const { leaseWait } = this.#role;
    this.#set({
      leaseWait: leaseWait && recall(leaseWait, this.#now),
      lastRead: undefined,
    });
    this.#recallEndings();
  }

  #recallEndings(): void {
    const { endWaits } = this.#role;
    this.#set({
      endWaits: new Map([...endWaits].map(([copy, wait]) => [copy, recall(wait, this.#now)])),
    });
  }

  /** Nobody was silent while the session had no rights. */
  #comesBack(): void {
    const { barred, leaseWait } = this.#role;
    if (!barred) return;
    this.#set({ leaseWait: leaseWait && startAgain(leaseWait, this.#now) });
    this.#startWaitsAgain();
  }

  #startWaitsAgain(): void {
    const { readWait, endWaits } = this.#role;
    const now = this.#now;
    this.#set({
      readWait: readWait && startAgain(readWait, now),
      endWaits: new Map([...endWaits].map(([copy, wait]) => [copy, startAgain(wait, now)])),
    });
  }

  #setLease(lease: Lease): void {
    this.#set({ lease, ...(isGone(lease) ? { hasLetGo: this.#role.letsGo } : {}) });
  }

  #changeLease(change: LeaseChange): void {
    this.#setLease(change.lease);
    for (const notice of change.tell) this.#tell(notice);
    if (change.mail === "hold") {
      this.#stopReading();
      this.#recallEndings();
      if (!this.#role.mail.held) this.#startWaitsAgain();
      this.#set({ mail: hold(this.#role.mail), letGoBy: this.#now + END_MS });
    } else if (change.mail === "lose") {
      this.#stopReading();
      this.#recallEndings();
      const paused = [...this.#role.endWaits].filter(([, wait]) => wait.until > this.#now);
      this.#set({ mail: lose(this.#role.mail), endWaits: new Map(paused) });
    }
  }

  #tell(notice: RoleNotice): void {
    this.#acts.push({ kind: "tell", notice });
  }

  #answered(call: number, answer: RoleAnswer): void {
    const { leaseWait, readWait, lastRead, endWaits, lease } = this.#role;
    if (lastRead?.call === call) this.#set({ lastRead: undefined });
    if (leaseWait?.call === call) {
      this.#leaseAnswered(leaseWait, answer);
      return;
    }
    if (readWait?.call === call) {
      this.#pageAnswered(readWait, answer as RoleCatchupAnswer);
      return;
    }
    for (const [copy, wait] of endWaits) {
      if (wait.call === call) {
        this.#endAnswered(copy, wait, answer as RoleEndAnswer);
        return;
      }
    }
    if (lastRead?.call !== call || lastRead.epoch !== lease.epoch) return;
    if (answer.result === "not_allowed") this.#changeLease(notAllowed(lease));
    if (answer.result === "superseded" && !lease.stale) this.#epochEnded("superseded");
  }

  #leaseAnswered(wait: Wait, answer: RoleAnswer): void {
    const now = this.#now;
    const { lease, inputs } = this.#role;
    if (answer.result === "unavailable") {
      const leaseWait = pause(answer.retry_after_ms, now, inputs.random, wait);
      const rest = leaseWait.until;
      if (lease.open?.verb === "release") {
        this.#set({ leaseWait, releaseRest: rest });
        this.#countRelease(lease.open.epoch, -1);
      } else this.#set({ leaseWait, leaseRest: rest });
      return;
    }
    this.#set({ leaseWait: undefined });
    switch (lease.open?.verb) {
      case "claim":
        this.#changeLease(
          claimAnswered(lease, answer as Definite<RoleClaimAnswer>, now, inputs.random)
        );
        break;
      case "read": {
        const read = answer as Definite<RoleLeaseRead>;
        this.#reply(({ asked }) => asked, read);
        this.#changeLease(readAnswered(lease, read, now, inputs.random));
        break;
      }
      case "release":
        this.#changeLease(released(lease, now));
        break;
    }
  }

  #reply(which: (question: Question) => boolean, answer: Definite<RoleLeaseRead> | "not-known") {
    const { questions } = this.#role;
    for (const question of questions) {
      if (which(question)) this.#acts.push({ kind: "holder", ask: question.ask, answer });
    }
    this.#set({ questions: questions.filter((question) => !which(question)) });
  }

  #pageAnswered(wait: Wait, answer: RoleCatchupAnswer): void {
    const now = this.#now;
    const { lease, mail, after, inputs } = this.#role;
    if (answer.result === "page" && answer.more && answer.next <= after) return;
    if (answer.result === "unavailable") {
      this.#set({ readWait: pause(answer.retry_after_ms, now, inputs.random, wait) });
      return;
    }
    this.#set({ readWait: undefined });
    if (answer.result === "page") {
      const { state, newer } = takePage(mail, after, answer, inputs.read);
      this.#set({ mail: state });
      for (const told of newer) this.#tell({ kind: "newer", ...told });
      return;
    }
    if (answer.result === "not_allowed") {
      this.#changeLease(notAllowed(lease));
      return;
    }
    this.#epochEnded(answer.result);
  }

  #endAnswered(copy: string, wait: Wait, answer: RoleEndAnswer): void {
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
    this.#epochEnded(answer.result);
  }

  #epochEnded(result: "claim_again" | "superseded"): void {
    const { lease, leaseWait, inputs } = this.#role;
    this.#changeLease(
      result === "superseded"
        ? superseded(lease, this.#now)
        : claimAgain(lease, this.#now, inputs.random)
    );
    const isDropped = lease.open?.verb === "claim" && this.#role.lease.open === undefined;
    if (isDropped && leaseWait) this.#set({ leaseWait: recall(leaseWait, this.#now) });
  }

  finish(): RoleStep {
    this.#changeLease(holderBy(this.#role.lease, this.#now));
    this.#reply(({ by }) => by <= this.#now, "not-known");
    const isLeaving = this.#role.lease.leaving !== undefined;
    if (isLeaving) this.#callEndings();
    this.#keepUnreleased();
    this.#callLease();
    this.#callRead();
    if (!isLeaving) this.#callEndings();
    this.#give();
    this.#watch();
    const { lease, questions } = this.#role;
    if (lease.holderBy !== undefined) this.#due.push(lease.holderBy);
    for (const { by } of questions) this.#due.push(by);
    const at = this.#due.length === 0 ? {} : { at: Math.min(...this.#due) };
    return { role: this.#role, acts: this.#acts, ...at };
  }

  #canGo(wait: Wait | undefined): boolean {
    if (wait === undefined || isDue(wait, this.#now)) return true;
    this.#due.push(wait.until);
    return false;
  }

  #send(request: RoleRequest, before: Wait | undefined): Wait {
    const call = this.#role.calls + 1;
    this.#set({ calls: call });
    this.#acts.push({ kind: "call", call, request });
    const wait = ask(call, this.#now, this.#role.inputs.random, before);
    this.#due.push(wait.until);
    return wait;
  }

  #countRelease(epoch: bigint, by: 1 | -1): void {
    const { releaseTries } = this.#role;
    const unanswered = releaseTries?.epoch === epoch ? releaseTries.unanswered : 0;
    this.#set({ releaseTries: { epoch, unanswered: unanswered + by } });
  }

  #keepUnreleased(): void {
    const { lease, leaseWait, releaseTries } = this.#role;
    if (!mayClaim(lease)) return;
    const epoch = lease.stray ?? (lease.leaving === undefined ? undefined : lease.epoch);
    if (epoch === undefined) return;
    if (releaseTries?.epoch === epoch && releaseTries.unanswered > 0) return;
    if (leaseWait?.call === undefined) this.#set({ leaseWait: undefined });
    this.#changeLease(kept(lease, epoch, this.#now));
  }

  #callLease(): void {
    const { up, ending, mail, leaseWait, leaseRest, releaseRest, letGoBy, endsBy, questions } =
      this.#role;
    const readDue = this.#role.lease.readDue || questions.some(({ asked }) => !asked);
    const lease: Lease = { ...this.#role.lease, readDue };
    const settled = lease.voided || isSettled(this.#role) || this.#now >= letGoBy;
    if (lease.leaving !== undefined && !settled) this.#due.push(letGoBy);
    const { open } = lease;
    const next = nextCall(lease, this.#now, settled);
    const call = open === undefined ? next.call : again(open, lease, this.#now, settled);
    const passesAt = this.#passesAt(call, open);
    if (this.#now < passesAt && !this.#canGo(leaseWait)) {
      this.#due.push(passesAt);
      return;
    }
    if (open === undefined && next.at !== undefined) this.#due.push(next.at);
    const blocked = leaseWait ?? { since: this.#now, tries: 0, until: this.#now };
    if (call === undefined) {
      const isCutOff = !up && claimsOnceConnected(lease, this.#now);
      this.#set({ leaseWait: isCutOff ? blocked : undefined });
      return;
    }
    const forReceipts = lease.stale && mail.endings.length > 0;
    if (ending && call.verb !== "release" && !forReceipts) return;
    if (!up) {
      this.#set({ leaseWait: blocked });
      return;
    }
    const endsFirst = lease.leaving !== undefined && !lease.voided && mail.endings.length > 0;
    const releaseAt = endsFirst ? Math.max(releaseRest, endsBy) : releaseRest;
    const rest = call.verb === "release" ? releaseAt : leaseRest;
    if (this.#now < rest) {
      this.#set({ leaseWait: { ...blocked, call: undefined, until: rest, named: true } });
      this.#due.push(rest);
      return;
    }
    if (call.verb === "release") this.#countRelease(call.epoch, 1);
    this.#set({ lease: sent(lease, call, this.#now) });
    if (call.verb === "read") {
      this.#set({ questions: questions.map((question) => ({ ...question, asked: true })) });
    }
    const isAnother = open !== undefined && open.verb !== call.verb;
    const before = isAnother ? leaseWait && recall(leaseWait, this.#now) : leaseWait;
    this.#set({ leaseWait: this.#send(this.#leaseRequest(call), before) });
  }

  /** When `call` may go although the wait of the call before it is not over: a release passes the
   * pause that another call was given, and another call than the open one passes its repeats. */
  #passesAt(call: LeaseCall | undefined, open: LeaseCall | undefined): number {
    const { up, lease, leaseWait, releaseRest } = this.#role;
    if (call === undefined || leaseWait === undefined || !up) return Infinity;
    if (leaseWait.call === undefined) return call.verb === "release" ? releaseRest : Infinity;
    if (open === undefined || open.verb === "release" || open.verb === call.verb) return Infinity;
    return (open.verb === "read" ? lease.lookedAt : lease.claimedAt) + REPEAT_FIRST_MS;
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
    return up && !lease.stale ? lease.epoch : undefined;
  }

  #goesOn(): boolean {
    const { ending, lease } = this.#role;
    return !ending && !lease.stale && lease.leaving === undefined;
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
    this.#set({ readWait: sent, lastRead: { call: this.#role.calls, epoch } });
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
    if (give !== undefined && !this.#isTime) {
      this.#due.push(this.#now);
      return;
    }
    this.#set({ mail: state });
    if (at !== undefined) this.#due.push(at);
    if (give === undefined) return;
    this.#acts.push({ kind: "give", ...give });
    this.#due.push(this.#now);
  }

  #watch(): void {
    const { silent, stuckHost } = this.#role;
    const nowSilent = this.#standstill(this.#serviceWait(), silent);
    if (nowSilent !== silent) {
      if (nowSilent === undefined) this.#tell({ kind: "answers" });
      else this.#tell({ kind: "silent", since: nowSilent.since });
      this.#line(nowSilent, silent);
      this.#set({ silent: nowSilent });
    }
    const nowStuck = this.#standstill(this.#hostWait(), stuckHost);
    if (nowStuck !== stuckHost) {
      this.#line(nowStuck, stuckHost);
      this.#set({ stuckHost: nowStuck });
    }
  }

  #line(starts: Standstill | undefined, stops: Standstill | undefined): void {
    const still = starts ?? stops;
    if (still === undefined) return;
    this.#acts.push({ kind: "line", ...still, moves: starts === undefined });
  }

  #standstill(wait: Standstill | undefined, told: Standstill | undefined): Standstill | undefined {
    if (wait === undefined) return undefined;
    const isRefusal = wait.what === "refused-gap";
    const by = isRefusal ? wait.since : wait.since + SILENT_MS;
    if (this.#now < by) {
      this.#due.push(by);
      return undefined;
    }
    return told !== undefined && (told.what === "refused-gap") === isRefusal ? told : wait;
  }

  #hostWait(): Standstill | undefined {
    const { lease, mail } = this.#role;
    if (lease.epoch === undefined) return undefined;
    const refused = refusedGapSince(mail);
    if (refused !== undefined) return { what: "refused-gap", since: refused };
    const since = hostSince(mail);
    return since === undefined ? undefined : { what: "host", since };
  }

  #serviceWait(): Standstill | undefined {
    const { barred, leaseWait, readWait, endWaits, mail } = this.#role;
    if (barred) return undefined;
    let oldest: Wait | undefined;
    const ends = mail.endings.map(({ copy }) => endWaits.get(copy));
    for (const wait of [leaseWait, mail.held ? readWait : undefined, ...ends]) {
      if (wait !== undefined && (oldest === undefined || wait.since < oldest.since)) oldest = wait;
    }
    if (oldest === undefined) return undefined;
    return { what: oldest.named ? "pause" : "answer", since: oldest.since };
  }
}
