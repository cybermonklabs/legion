import type { SessionList } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { OpenCall, Owed, Place, Sent, Taking } from "./list-order-facts";
import type { KnownMail } from "./list-order-service";
import type { TopicJudge } from "./list-order-topics";

/** The whole list that is owed. The topics in `unsaved` had a removal without a save since the list is fixed. */
export interface LostList {
  readonly base: ListCall["base"];
  topics: readonly string[];
  readonly unsaved: Set<string>;
  isSent: boolean;
}

interface Question {
  readonly waiting?: Taking & { readonly list: SessionList };
  endOut?: number;
}

/** What the library owes the service by rules 6, 7 and 13: each debt has one beginning and one end, and no other event
 * ends it. */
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

  /** The newest try of the call that is out. By rule 13 a heartbeat's other log can wait for its answer, not longer. */
  sees(out: ListCall | undefined): void {
    this.#out = out;
    if (!this.#isWaiting || out?.start === false) return;
    this.#isWaiting = false;
    if (this.start === "may") this.start = "yes";
  }

  /** The call before the sign-in for another log can go once more on its own base. */
  needsNullBase({ start }: ListCall): boolean {
    return this.nullBase === "yes" && (start || !this.#isWaiting);
  }

  get isOfNew(): boolean {
    return this.#beganNew && !this.#isStored;
  }

  /** No sign-in is owed or out, and the library has left out one that it may send. */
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

  /** Once the sign-in is out, what the call before it adds counts no more. */
  isReplaced({ since, signInAt = 0 }: OpenCall): boolean {
    return since < this.#owedAt && signInAt > this.#owedAt;
  }

  /** The sign-in for another log or for `replaces_wanted` abandons each list that went out before it was owed. */
  replaces(call: ListCall, { at, call: before }: Sent): boolean {
    const isForOther = call.base === null && before.base !== null && at < this.#further.at;
    return call.start && (at < this.#owedAt || isForOther);
  }

  /** A heartbeat wanted `replaces` after this start went out, and was heard after its answer. */
  mayStartAgain(): void {
    if (this.start === "no") this.start = "may";
  }

  hasNoList({ base, whole }: ListCall, topics: readonly string[]): void {
    this.#hasReached();
    this.start = "yes";
    this.#isWaiting = false;
    this.#isForLogAlone = false;
    if (whole && this.lost !== undefined) return;
    this.lost = { base, topics: base === null ? [] : topics, unsaved: new Set(), isSent: false };
    this.question = base === null ? {} : undefined;
  }

  isTooLong(sent: Sent): void {
    this.tooLong = [...this.tooLong, sent];
  }

  #isNumberAsked(since: number): boolean {
    return this.#heardNumber !== undefined && since > this.#heardNumber.at;
  }

  /** A call that was out before the number came settles it where its list reaches it. Else one more list may go. */
  hearsList(list: SessionList, since: number): void {
    const heard = this.#heardNumber;
    const isReached =
      heard !== undefined &&
      heard.log === list.log_id &&
      heard.seq !== null &&
      (heard.seq < heard.base ? list.list_seq === heard.seq : list.list_seq >= heard.seq);
    const isSettled = isReached || heard?.seq === null || this.#isNumberAsked(since);
    if (heard === undefined || isSettled) this.#hasReached();
    else {
      this.query = "may";
      this.#heardNumber = { ...heard, isSure: false };
    }
  }

  /** After the `stored` of a start that is out no further one goes for the log alone, if it stands under that log. */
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

  takesIn({ log, seq }: Place): void {
    if (this.#heardNumber?.log === log && this.#heardNumber.seq === seq) this.#hasReached();
    this.#isRunning = true;
    this.lost = undefined;
    if (this.start === "no" || log !== this.#otherThan) this.#otherThan = undefined;
    this.nullBase = this.#otherThan === undefined ? "no" : "may";
  }

  /** While the host is asked, the log and the number count for nothing. No start is asked for by a heartbeat that went
   * out before the start that is out. */
  beats(
    mail: KnownMail,
    known: Place | undefined,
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
    if (this.lost !== undefined || mail.list_seq === known.seq) return;
    const isAsked = this.#isNumberAsked(call?.since ?? 0);
    if (isAsked && this.#heardNumber?.isSure) return;
    this.query = isAsked ? "may" : "yes";
    this.#heardNumber = {
      log: mail.log_id,
      seq: mail.list_seq,
      base: known.seq,
      at: now,
      isSure: !isAsked,
    };
  }

  /** Whether a live copy of this log begins a sign-in. It does so too while the host is asked. */
  hearsOtherLog(log: string, known: Place | undefined, now: number): boolean {
    if (known === undefined || known.log === log) return false;
    if (this.#isWaiting) {
      this.#owesStart(now, log);
      return true;
    }
    return this.#isInOtherLog(known.log, log, now) || this.question?.waiting !== undefined;
  }

  /** While the base is null, and before the first list of a program is taken in, no log is another one. */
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

  /** A start that is not out yet is the one that is asked for. After one that is out a further one may go. */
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
