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
  repeatRead,
  startRead,
  takeAnswer,
  takePage,
} from "./hand-over";
import type { RoleItem, RoleNotice, RoleWord } from "./host";
import {
  again,
  claimAgain,
  claimAnswered,
  connected,
  type Definite,
  giveUp,
  heartbeat,
  holderBy,
  type Lease,
  type LeaseCall,
  type LeaseChange,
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
import { ask, isDue, pause, recall, type Wait } from "./wait";

/** How long a role that the host lets go waits for the host's open calls and their receipts. */
export const LET_GO_MS = 4_000;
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

/** What comes to a role from outside. */
export type RoleEvent =
  | { readonly kind: "want"; readonly previous?: string }
  /** By force, from the holder that the host saw with the epoch `seen`. */
  | { readonly kind: "take"; readonly seen?: bigint }
  | { readonly kind: "let-go"; readonly mode: RoleReleaseMode }
  /** The host asks who holds the role, under a number of its own. */
  | { readonly kind: "who"; readonly ask: number }
  /** The answer to a call of the host, or "not-now" where the call failed. */
  | { readonly kind: "word"; readonly call: number; readonly word: RoleWord }
  | { readonly kind: "answer"; readonly call: number; readonly answer: RoleAnswer }
  | { readonly kind: "push"; readonly epoch: bigint }
  /** The session's heartbeat goes out. */
  | { readonly kind: "beat" }
  | { readonly kind: "down" | "up" }
  /** The session goes on under other rights, on a connection that stands. */
  | { readonly kind: "rights" }
  /** The program ends: what is open is brought to its end, and the role stays the session's. */
  | { readonly kind: "end" }
  | { readonly kind: "time" };

export type RoleAct =
  | { readonly kind: "call"; readonly call: number; readonly request: RoleRequest }
  | {
      readonly kind: "give";
      readonly call: number;
      readonly item: RoleItem;
      readonly number: number;
    }
  | { readonly kind: "tell"; readonly notice: RoleNotice }
  | {
      readonly kind: "holder";
      readonly ask: number;
      readonly answer: Definite<RoleLeaseRead> | "not-known";
    }
  /** For the log: the role stands still, or moves again. */
  | {
      readonly kind: "line";
      readonly what: Standstill["what"];
      readonly since: number;
      readonly moves: boolean;
    };

interface Standstill {
  /** What the role waits for: its host, an answer, or the end of a pause that the service named. */
  readonly what: "host" | "answer" | "pause";
  readonly since: number;
}

/** What stays the same for as long as a role's object lives. */
export interface RoleInputs {
  readonly name: { readonly role: string; readonly project: string };
  readonly me: Lease["me"];
  readonly read: (mail: RoleMailCopy) => CopyReading;
  readonly random: () => number;
}

interface Question {
  readonly ask: number;
  readonly by: number;
  /** A read went out after the question. */
  readonly asked: boolean;
}

/** All that the library knows of one role. Three kinds of calls wait each for itself: the one about
 *  who holds the role, the read of its mail, and one for each copy whose end has no answer. */
export interface Role {
  readonly inputs: RoleInputs;
  readonly up: boolean;
  readonly ending: boolean;
  readonly lease: Lease;
  readonly mail: HandOver;
  readonly calls: number;
  readonly leaseWait: Wait | undefined;
  readonly readWait: Wait | undefined;
  /** The `after` of the open read. */
  readonly after: bigint;
  readonly endWaits: ReadonlyMap<string, Wait>;
  /** By then the release of a role that the host lets go waits for nothing more. */
  readonly letGoBy: number;
  readonly questions: readonly Question[];
  /** When the service last gave a definite answer. */
  readonly answeredAt: number;
  readonly silent: Standstill | undefined;
  readonly stuckHost: Standstill | undefined;
}

export interface RoleStep {
  readonly role: Role;
  readonly acts: readonly RoleAct[];
  /** When the next step is due if nothing comes before. It can be the present moment, so that the
   *  caller takes in every event that has come before one more item is given. */
  readonly at?: number;
}

export function newRole(inputs: RoleInputs): Role {
  return {
    inputs,
    up: false,
    ending: false,
    lease: newLease(inputs.me),
    mail: newHandOver(),
    calls: 0,
    leaseWait: undefined,
    readWait: undefined,
    after: 0n,
    endWaits: new Map(),
    letGoBy: 0,
    questions: [],
    answeredAt: Number.NEGATIVE_INFINITY,
    silent: undefined,
    stuckHost: undefined,
  };
}

/** Nothing waits for the host or for the answer to a receipt or a refusal. */
export function isSettled({ mail }: Role): boolean {
  return hostIsDone(mail) && mail.endings.length === 0;
}

/** The calls whose answer still counts. */
export function openCalls({ leaseWait, readWait, endWaits }: Role): ReadonlySet<number> {
  const calls = [leaseWait, readWait, ...endWaits.values()].map((wait) => wait?.call);
  return new Set(calls.filter((call) => call !== undefined));
}

/** Takes one event in, and says what is to be done now. It alone makes the decisions of a role. */
export function step(role: Role, event: RoleEvent, now: number): RoleStep {
  const next = new Step(role, now);
  next.take(event);
  return next.finish();
}

class Step {
  #role: Role;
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
    switch (event.kind) {
      case "want":
        this.#set({ lease: want(lease, now, event.previous) });
        break;
      case "take":
        this.#set({ lease: take(lease, event.seen) });
        break;
      case "let-go":
        this.#set({ lease: giveUp(lease, event.mode), letGoBy: now + LET_GO_MS });
        this.#stopReading();
        break;
      case "who":
        this.#set({
          lease: { ...lease, check: true },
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
        this.#set({ up: true, lease: connected(lease, now) });
        break;
      case "rights":
        this.#set({ up: true, lease: rightsChanged(lease, now) });
        this.#recallAll();
        break;
      case "end":
        this.#set({ ending: true });
        this.#stopReading();
        break;
      case "time":
        return;
    }
  }

  /** Only a new read says what is unread, and the open one counts no more. */
  #stopReading(): void {
    const { mail, readWait } = this.#role;
    this.#set({ mail: cut(mail), readWait: readWait && recall(readWait, this.#now) });
  }

  #recallAll(): void {
    this.#stopReading();
    const { leaseWait } = this.#role;
    this.#set({ leaseWait: leaseWait && recall(leaseWait, this.#now) });
    this.#recallEndings();
  }

  #recallEndings(): void {
    const { endWaits } = this.#role;
    this.#set({
      endWaits: new Map([...endWaits].map(([copy, wait]) => [copy, recall(wait, this.#now)])),
    });
  }

  #changeLease(change: LeaseChange): void {
    this.#set({ lease: change.lease });
    for (const notice of change.tell) this.#tell(notice);
    if (change.mail === "hold") {
      this.#stopReading();
      this.#recallEndings();
      this.#set({ mail: hold(this.#role.mail) });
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
    const { leaseWait, readWait, endWaits } = this.#role;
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
  }

  #definite(): void {
    this.#set({ answeredAt: this.#now });
  }

  #leaseAnswered(wait: Wait, answer: RoleAnswer): void {
    const now = this.#now;
    const { lease, inputs } = this.#role;
    if (answer.result === "unavailable") {
      this.#set({ leaseWait: pause(answer.retry_after_ms, now, inputs.random, wait) });
      return;
    }
    this.#definite();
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
    this.#definite();
    this.#set({ readWait: undefined });
    if (answer.result === "page") {
      const { state, newer } = takePage(mail, after, answer, inputs.read);
      this.#set({ mail: state });
      for (const mail of newer) this.#tell({ kind: "newer", mail });
      return;
    }
    if (answer.result === "not_allowed") {
      this.#changeLease(notAllowed(lease, lease.epoch ?? 0n));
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
    this.#definite();
    endWaits.delete(copy);
    this.#set({ endWaits });
    if (answer.result === "done") {
      this.#set({ mail: ended(this.#role.mail, copy) });
      return;
    }
    this.#epochEnded(answer.result);
  }

  /** The answer to a call that named the present epoch, since no other call's answer gets here. */
  #epochEnded(result: "claim_again" | "superseded"): void {
    const { lease, inputs } = this.#role;
    if (lease.epoch === undefined) return;
    this.#changeLease(
      result === "superseded"
        ? superseded(lease, lease.epoch, this.#now)
        : claimAgain(lease, lease.epoch, this.#now, inputs.random)
    );
  }

  finish(): RoleStep {
    this.#changeLease(holderBy(this.#role.lease, this.#now));
    this.#reply(({ by }) => by <= this.#now, "not-known");
    this.#callLease();
    this.#callRead();
    this.#callEndings();
    this.#give();
    this.#watch();
    const { lease, questions } = this.#role;
    if (lease.holderBy !== undefined) this.#due.push(lease.holderBy);
    for (const { by } of questions) this.#due.push(by);
    const at = this.#due.length === 0 ? {} : { at: Math.min(...this.#due) };
    return { role: this.#role, acts: this.#acts, ...at };
  }

  /** Whether a call can go now. If not, the time at which it can is noted. */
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

  #callLease(): void {
    const { up, ending, lease, mail, leaseWait, letGoBy } = this.#role;
    if (!up || !this.#canGo(leaseWait)) return;
    const settled = isSettled(this.#role) || this.#now >= letGoBy;
    const next: { lease: Lease; call?: LeaseCall; at?: number } =
      lease.open === undefined ? { lease, ...nextCall(lease, this.#now, settled) } : again(lease);
    if (next.at !== undefined) this.#due.push(next.at);
    if (lease.leaving !== undefined && !settled) this.#due.push(letGoBy);
    const { call } = next;
    if (call === undefined) {
      this.#set({ leaseWait: undefined });
      return;
    }
    const forReceipts = lease.stale && mail.endings.length > 0;
    if (ending && call.verb !== "release" && !forReceipts) return;
    this.#set({ lease: sent(next.lease, call, this.#now) });
    if (call.verb === "read") {
      const questions = this.#role.questions.map((question) => ({ ...question, asked: true }));
      this.#set({ questions });
    }
    this.#set({ leaseWait: this.#send(this.#leaseRequest(call), leaseWait) });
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

  /** The epoch that a call about mail names, while one can go. */
  #epoch(): bigint | undefined {
    const { up, lease } = this.#role;
    return up && !lease.stale ? lease.epoch : undefined;
  }

  /** The role's mail goes on: its host does not let it go, and the program does not end. */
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
    if (mail.reading) this.#set({ mail: repeatRead(mail) });
    else {
      const { state, after } = startRead(mail);
      this.#set({ mail: state, after });
    }
    const request = { ...this.#role.inputs.name, holder_epoch: epoch, after: this.#role.after };
    this.#set({ readWait: this.#send({ verb: "catchup", request }, readWait) });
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
    this.#set({ mail: state });
    if (at !== undefined) this.#due.push(at);
    if (give === undefined) return;
    this.#acts.push({ kind: "give", ...give });
    this.#due.push(this.#now);
  }

  /** A role that stands still is never silent, and says once that it moves again. */
  #watch(): void {
    const { silent, stuckHost, mail, lease } = this.#role;
    const nowSilent = this.#standstill(this.#serviceWait(), silent);
    if (nowSilent !== silent) {
      if (nowSilent === undefined) this.#tell({ kind: "answers" });
      else this.#tell({ kind: "silent", since: nowSilent.since });
      this.#line(nowSilent, silent);
      this.#set({ silent: nowSilent });
    }
    const since = lease.epoch === undefined ? undefined : hostSince(mail);
    const nowStuck = this.#standstill(
      since === undefined ? undefined : { what: "host", since },
      stuckHost
    );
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

  /** `told` stays as it was told until the role moves. */
  #standstill(wait: Standstill | undefined, told: Standstill | undefined): Standstill | undefined {
    if (wait === undefined) return undefined;
    const by = wait.since + SILENT_MS;
    if (this.#now >= by) return told ?? wait;
    this.#due.push(by);
    return undefined;
  }

  /** The oldest call that waits for a definite answer, since the last one that the role had. */
  #serviceWait(): Standstill | undefined {
    const { leaseWait, readWait, endWaits, answeredAt, mail } = this.#role;
    let oldest: Wait | undefined;
    const ends = mail.endings.map(({ copy }) => endWaits.get(copy));
    for (const wait of [leaseWait, mail.held ? readWait : undefined, ...ends]) {
      if (wait !== undefined && (oldest === undefined || wait.since < oldest.since)) oldest = wait;
    }
    if (oldest === undefined) return undefined;
    return {
      what: oldest.named ? "pause" : "answer",
      since: Math.max(oldest.since, answeredAt),
    };
  }
}
