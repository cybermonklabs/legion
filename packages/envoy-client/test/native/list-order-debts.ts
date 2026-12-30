import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import {
  type Held,
  isSameHeld,
  type OpenCall,
  type Owed,
  type Sent,
  type Taking,
} from "./list-order-facts";
import type { KnownMail } from "./list-order-service";
import type { TopicJudge } from "./list-order-topics";

type NoList = Extract<SessionListResult, { readonly status: "no_list" }>;

export interface LostList {
  readonly base: ListCall["base"];
  lastWrite: string | null;
  readonly cameBy?: bigint;
  isGiven: boolean;
  topics: readonly string[];
  readonly unsaved: Set<string>;
  isSent: boolean;
}

interface Question {
  readonly waiting?: Taking & { readonly list: SessionList };
  endOut?: number;
}

export class Debts {
  start: Owed = "yes";
  rights = false;
  query: Owed = "no";
  nullBase: Owed = "no";
  lost?: LostList;
  question?: Question;
  tooLong: readonly Sent[] = [];
  isStartLeft = false;
  #heardNumber?: {
    readonly log: string;
    readonly seq: bigint | null;
    readonly write: string | null;
    readonly base: bigint;
    readonly at: number;
    readonly isSure: boolean;
  };
  #out?: ListCall;
  #owedAt = 0;
  #doubtful = 0;
  #further: { readonly at: number; readonly log?: string } = { at: 0 };
  #otherThan?: string;
  #isForLogAlone = false;
  #isWaiting = false;
  #isRunning = false;
  #isStored = false;
  #beganNew = false;

  starts(isNew: boolean): void {
    this.start = "yes";
    this.rights = false;
    this.#hasReached();
    this.nullBase = "no";
    this.lost = undefined;
    this.question = undefined;
    this.tooLong = [];
    this.isStartLeft = false;
    this.#out = undefined;
    this.#otherThan = undefined;
    this.#isWaiting = false;
    this.#isRunning = false;
    this.#isStored = false;
    this.#beganNew = isNew;
  }

  sees(out: ListCall | undefined): void {
    this.#out = out;
    if (!this.#isWaiting || out?.start === false) return;
    this.#isWaiting = false;
    if (this.start === "may") this.start = "yes";
  }

  needsNullBase({ start }: ListCall): boolean {
    return this.nullBase === "yes" && (start || !this.#isWaiting);
  }

  get isOfNew(): boolean {
    return this.#beganNew && !this.#isStored;
  }

  get isSignedIn(): boolean {
    if (this.rights || this.lost !== undefined || this.#out?.start) return false;
    return this.start === "no" || (this.start === "may" && this.isStartLeft);
  }

  isSure({ at }: Sent): boolean {
    return at > this.#doubtful;
  }

  isAbandoned(since: number): boolean {
    return since <= this.#doubtful;
  }

  isReplaced({ since, signInAt = 0 }: OpenCall): boolean {
    return since < this.#owedAt && signInAt > this.#owedAt;
  }

  replaces(call: ListCall, { at, call: before }: Sent): boolean {
    const isForOther = call.base === null && before.base !== null && at < this.#further.at;
    return call.start && (at < this.#owedAt || isForOther);
  }

  mayStartAgain(): void {
    if (this.start === "no") this.start = "may";
  }

  hasNoList(
    { base, whole }: ListCall,
    { last_write: lastWrite, came_by: cameBy }: NoList,
    known?: Held & { readonly topics: readonly string[] }
  ): boolean {
    this.#hasReached();
    this.start = "yes";
    this.#isWaiting = false;
    this.#isForLogAlone = false;
    const { lost } = this;
    const isAgain = whole && lost !== undefined;
    if (isAgain && lost.cameBy === cameBy) {
      lost.lastWrite = lastWrite;
      return false;
    }
    const isKept = !isAgain && base !== null && known !== undefined && known.cameBy === cameBy;
    this.lost = {
      base,
      lastWrite,
      ...(cameBy === undefined ? {} : { cameBy }),
      isGiven: false,
      topics: isKept ? known.topics : [],
      unsaved: new Set(),
      isSent: false,
    };
    this.question = isKept ? undefined : {};
    return !isAgain;
  }

  isTooLong(sent: Sent): void {
    this.tooLong = [...this.tooLong, sent];
  }

  #isNumberAsked(since: number): boolean {
    return this.#heardNumber !== undefined && since > this.#heardNumber.at;
  }

  hearsList(list: SessionList, since: number): void {
    const heard = this.#heardNumber;
    const isReached =
      heard !== undefined &&
      heard.log === list.log_id &&
      heard.seq !== null &&
      (heard.seq === list.list_seq
        ? heard.write === list.write
        : heard.base <= heard.seq && heard.seq < list.list_seq);
    const isSettled = isReached || heard?.seq === null || this.#isNumberAsked(since);
    if (heard === undefined || isSettled) this.#hasReached();
    else {
      this.query = "may";
      this.#heardNumber = { ...heard, isSure: false };
    }
  }

  isStored({ call, at }: Sent, log: string): void {
    const { at: askedAt, log: other } = this.#further;
    const isUnderOther = other === log && this.#isForLogAlone;
    if (call.start) this.start = at > askedAt || isUnderOther ? "no" : "may";
    else if (isUnderOther) this.start = "no";
    this.rights = false;
    this.#isStored = true;
  }

  #hasReached(): void {
    this.query = "no";
    this.#heardNumber = undefined;
  }

  takesIn({ log, seq, write }: Held): void {
    const heard = this.#heardNumber;
    if (heard?.log === log && heard.seq === seq && heard.write === write) this.#hasReached();
    this.#isRunning = true;
    this.lost = undefined;
    if (this.start === "no" || log !== this.#otherThan) this.#otherThan = undefined;
    this.nullBase = this.#otherThan === undefined ? "no" : "may";
  }

  beats(
    mail: KnownMail,
    known: Held | undefined,
    call: OpenCall | undefined,
    now: number,
    sentAt: number
  ): void {
    const asksStart = sentAt > (call?.signInAt ?? 0);
    if (mail.replaces_wanted && asksStart) this.#owesStart(now);
    if (this.question !== undefined || known === undefined) return;
    if (mail.log_id !== known.log) {
      const isOwed = this.start === "yes";
      if (!this.#isInOtherLog(known.log, mail.log_id, now)) return;
      if (isOwed || this.#out?.start !== false) return;
      this.#isWaiting = true;
      this.start = "may";
      return;
    }
    const { list_seq, list_write } = mail;
    if (this.lost !== undefined || (list_seq === known.seq && list_write === known.write)) return;
    const isAsked = this.#isNumberAsked(call?.since ?? 0);
    if (isAsked && this.#heardNumber?.isSure) return;
    this.query = isAsked ? "may" : "yes";
    this.#heardNumber = {
      log: mail.log_id,
      seq: list_seq,
      write: list_write,
      base: known.seq,
      at: now,
      isSure: !isAsked,
    };
  }

  hearsOtherLog(log: string, known: Held | undefined, now: number): boolean {
    if (known === undefined || known.log === log) return false;
    if (this.#isWaiting) {
      this.#owesStart(now, log);
      return true;
    }
    return this.#isInOtherLog(known.log, log, now) || this.question?.waiting !== undefined;
  }

  #isInOtherLog(base: string, log: string, now: number): boolean {
    if (this.nullBase === "yes" || this.lost?.base === null || this.#out?.base === null)
      return false;
    if (!this.#isRunning) {
      if (this.question !== undefined) {
        this.nullBase = "may";
        this.#otherThan = base;
      }
      return false;
    }
    this.nullBase = this.#out?.start ? "may" : "yes";
    this.#otherThan = base;
    this.#owesStart(now, log);
    return true;
  }

  #owesStart(now: number, log?: string): void {
    const isOut = this.#out?.start === true;
    if (this.start === "yes" && !isOut) {
      if (log === undefined) this.#isForLogAlone = false;
      return;
    }
    this.#isWaiting = false;
    this.#isForLogAlone = log !== undefined;
    this.#further = { at: now, ...(log === undefined ? {} : { log }) };
    if (this.lost !== undefined) return;
    if (!isOut) this.#owedAt = now;
    if (!isOut || log !== undefined) this.#doubtful = now;
    this.start = "yes";
  }

  owed({ wishes, removals }: TopicJudge): string | undefined {
    if (this.lost !== undefined) return "rule 7: the whole list does not go after no_list";
    if (this.start === "yes") return "rule 7: an owed sign-in does not go";
    if (this.rights) return "rule 6: no list goes under the new rights";
    if (wishes.isOwed) return "rule 7: a wish of the host does not go";
    if (removals.isWordOwed) return 'rule 10: the word "saved" does not go';
    if (this.query === "yes") return "rule 13: another number in a heartbeat starts no list";
    return undefined;
  }
}
