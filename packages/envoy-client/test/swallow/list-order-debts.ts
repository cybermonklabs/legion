import type { SessionList } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native-swallow/follows";
import type { OpenCall, Owed, Place, Sent, Taking } from "./list-order-facts";
import type { KnownMail } from "./list-order-service";
import type { TopicJudge } from "./list-order-topics";

const REPLACES = "replaces_wanted";

export interface LostList {
  readonly base: ListCall["base"];
  topics: readonly string[];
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
  #heardNumber?: {
    readonly log: string;
    readonly seq: bigint | null;
    readonly base: bigint;
    readonly at: number;
    readonly isSure: boolean;
  };
  #doubtful = 0;
  #owedAt = 0;
  #owedFor?: string;
  #isStored = false;
  #beganNew = false;

  starts(isNew: boolean): void {
    this.start = "yes";
    this.rights = false;
    this.query = "no";
    this.#heardNumber = undefined;
    this.nullBase = "no";
    this.lost = undefined;
    this.question = undefined;
    this.#isStored = false;
    this.#beganNew = isNew;
    this.#owedFor = undefined;
  }

  get isOfNew(): boolean {
    return this.#beganNew && !this.#isStored;
  }

  isSure({ at }: Sent): boolean {
    return at > this.#doubtful;
  }

  isAbandoned(since: number): boolean {
    return since <= this.#doubtful;
  }

  /** The sign-in for another log or for `replaces_wanted` abandons each list that went out before it was owed. */
  replaces(call: ListCall, { at }: Sent): boolean {
    return call.start && at < this.#owedAt;
  }

  hasNoList({ base, whole }: ListCall, topics: readonly string[]): void {
    this.#hasReached();
    this.start = "yes";
    if (whole && this.lost !== undefined) return;
    this.lost = { base, topics: base === null ? [] : topics };
    this.question = base === null ? {} : undefined;
  }

  #isNumberAsked(since: number): boolean {
    return this.#heardNumber !== undefined && since > this.#heardNumber.at;
  }

  hearsList(list: SessionList, status: "stored" | "changed", since: number): void {
    const heard = this.#heardNumber;
    const isReached =
      heard !== undefined &&
      heard.log === list.log_id &&
      heard.seq !== null &&
      (heard.seq < heard.base ? list.list_seq === heard.seq : list.list_seq >= heard.seq);
    if (heard === undefined || isReached || this.#isNumberAsked(since)) this.#hasReached();
    else if (status === "changed" || heard.seq === null) {
      this.query = "may";
      if (heard.log !== list.log_id) this.#heardNumber = undefined;
      else if (heard.seq === null) this.#heardNumber = { ...heard, isSure: false };
    }
  }

  isStored(sent: Sent): void {
    if (sent.call.start) this.start = this.isSure(sent) ? "no" : "may";
    this.rights = false;
    this.#isStored = true;
    this.#owedFor = undefined;
  }

  #hasReached(): void {
    this.query = "no";
    this.#heardNumber = undefined;
  }

  takesIn({ log, seq }: Place): void {
    if (this.#heardNumber?.log === log && this.#heardNumber.seq === seq) this.#hasReached();
    if (this.#owedFor !== REPLACES) this.#owedFor = undefined;
    this.lost = undefined;
    this.nullBase = "no";
  }

  beats(mail: KnownMail, known: Place | undefined, call: OpenCall | undefined, now: number): void {
    if (this.lost !== undefined) return;
    const isOther = known !== undefined && mail.log_id !== known.log;
    if (isOther) this.#isInOtherLog(mail.log_id, now);
    if (mail.replaces_wanted && !this.#isReplacing(call)) this.#owesStart(REPLACES, now);
    if (isOther || known === undefined || mail.list_seq === known.seq) return;
    const isAsked = this.#isNumberAsked(call?.since ?? 0);
    if (isAsked && this.#heardNumber?.isSure) return;
    const isSure = this.question === undefined && !isAsked;
    this.query = isSure ? "yes" : "may";
    this.#heardNumber = { log: mail.log_id, seq: mail.list_seq, base: known.seq, at: now, isSure };
  }

  #isReplacing(call: OpenCall | undefined): boolean {
    return this.#owedFor === REPLACES && (call?.signInAt ?? 0) > this.#doubtful;
  }

  hearsOtherLog(log: string, known: Place | undefined, now: number): boolean {
    if (
      known === undefined ||
      known.log === log ||
      this.lost !== undefined ||
      this.start === "yes" ||
      this.rights
    )
      return false;
    this.#isInOtherLog(log, now);
    return true;
  }

  #isInOtherLog(log: string, now: number): void {
    const isSure = this.start !== "yes" && this.question === undefined;
    if (this.nullBase !== "yes") this.nullBase = isSure ? "yes" : "may";
    this.#owesStart(log, now);
  }

  #owesStart(why: string, now: number): void {
    if (this.start === "yes" && this.#owedFor === why) return;
    this.#owedFor = why;
    if (this.start !== "yes") {
      this.start = this.question === undefined ? "yes" : "may";
      if (this.start === "yes") this.#owedAt = now;
    }
    this.#doubtful = now;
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

  dropsDoubtful(): void {
    if (this.start === "may") this.start = "no";
    if (this.query === "may") this.query = "no";
    if (this.nullBase === "may") this.nullBase = "no";
  }
}
