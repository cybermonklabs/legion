import {
  type Adds,
  type Due,
  nothingDue,
  type Owed,
  type Place,
  type Sent,
} from "./list-order-facts";
import { CLOSED, type KnownMail, TOPICS } from "./list-order-service";
import { isMarkedFollow, type WishJudge } from "./list-order-wishes";

interface Removal {
  readonly notice: number;
  /** When the last answer that names it came. */
  namedAt: number;
  last: readonly Place[];
  savedAt?: number;
  isMaybeOver: boolean;
}

const isNewer = (one: Place, other: Place): boolean => one.log === other.log && one.seq > other.seq;

export class RemovalJudge {
  readonly #wishes: WishJudge;
  #due = nothingDue();
  readonly #told = new Map<string, Removal>();
  readonly #words = new Map<string, { readonly owed: Owed; readonly at: number }>();
  /** Said in `saved` by a call that was out when a newer answer named the removal again. */
  readonly #repeated = new Set<string>();
  #heard = new Set<string>();
  #now = 0;

  constructor(wishes: WishJudge) {
    this.#wishes = wishes;
  }

  begins(due: Due, now: number): void {
    this.#due = due;
    this.#now = now;
  }

  starts(): void {
    const told = [...this.#told].filter(([, { savedAt }]) => savedAt !== undefined);
    this.#heard = new Set([...this.#heard, ...told.map(([topic]) => topic)]);
    this.#told.clear();
    this.#words.clear();
  }

  get isTelling(): boolean {
    return this.#told.size > 0;
  }

  isTold(topic: string): boolean {
    return this.#told.has(topic);
  }

  isGone(topic: string, given: ReadonlySet<string>): boolean {
    return (
      this.#told.has(topic) &&
      !this.#wishes.waiting.some(
        (wish) => wish.topic === topic && wish.kind === "follow" && given.has(wish.id)
      )
    );
  }

  get isWordOwed(): boolean {
    return this.owedWords.length > 0;
  }

  hasWord(topic?: string): boolean {
    return topic === undefined ? this.#words.size > 0 : this.#words.has(topic);
  }

  get owedWords(): readonly string[] {
    return [...this.#words]
      .filter(
        ([topic, { owed }]) => owed === "yes" && this.#wishes.newest(topic)?.kind !== "unfollow"
      )
      .map(([topic]) => topic);
  }

  isSavedOff(topic: string): boolean {
    return this.#told.get(topic)?.savedAt !== undefined;
  }

  confirms({ call, at }: Sent): void {
    for (const topic of [...call.add, ...call.remove]) this.#doubtsWord(topic, Infinity);
    for (const topic of call.saved) {
      const word = this.#words.get(topic);
      if (word === undefined || word.at >= at) continue;
      if ((this.#told.get(topic)?.namedAt ?? 0) > at) this.#repeated.add(topic);
      this.#words.delete(topic);
    }
  }

  beats(
    { log_id, list_seq, taken_off }: KnownMail,
    at: number,
    adds: Adds,
    isCounted = true
  ): void {
    for (const topic of TOPICS) {
      const savedAt = this.#told.get(topic)?.savedAt;
      if (taken_off.get(CLOSED)?.includes(topic)) {
        const isAdded = adds.topics.has(topic);
        const place = { log: log_id, seq: list_seq ?? 0n };
        if (!isAdded || adds.isAbandoned) this.#isTakenOff(topic, place, isCounted && !isAdded);
      } else {
        this.#heard.delete(topic);
        if (savedAt !== undefined && at > savedAt) this.#isNamedNoMore(topic, isCounted);
        this.#doubtsWord(topic, at);
      }
    }
  }

  overBy(
    topic: string,
    how: {
      readonly holds: boolean;
      readonly isAdded: boolean;
      readonly place: Place;
      readonly sent: Sent;
    }
  ): Owed {
    const { holds, isAdded, place, sent } = how;
    const removal = this.#told.get(topic);
    if (removal === undefined) return "no";
    const { last, savedAt = Infinity, namedAt, isMaybeOver } = removal;
    if (isAdded || sent.at > (holds ? namedAt : savedAt)) return "yes";
    const before = last.filter((one) => holds && isNewer(place, one));
    if (before.length === last.length) return "yes";
    return isMaybeOver || before.length > 0 ? "may" : "no";
  }

  takesIn(
    topic: string,
    over: Owed,
    how: {
      readonly holds: boolean;
      readonly isNamed: boolean;
      readonly place: Place;
      readonly sent: Sent;
    }
  ): void {
    const { holds, isNamed, place, sent } = how;
    const removal = this.#told.get(topic);
    if (holds && removal !== undefined && over === "no") this.#due.older.add(topic);
    if (holds && over === "may") this.#due.mayBeOlder.add(topic);
    if (this.#repeated.delete(topic) && over !== "yes")
      this.#words.set(topic, { owed: "may", at: this.#now });
    if (over === "yes") this.#told.delete(topic);
    else if (over === "may" && removal !== undefined) removal.isMaybeOver = true;
    if (isNamed) this.#isTakenOff(topic, place, true);
    else {
      this.#heard.delete(topic);
      this.#doubtsWord(topic, sent.at);
    }
  }

  #isNamedNoMore(topic: string, isCounted: boolean): void {
    const removal = this.#told.get(topic);
    if (isCounted) this.#told.delete(topic);
    else if (removal !== undefined) removal.isMaybeOver = true;
  }

  #doubtsWord(topic: string, sentAt: number): void {
    const word = this.#words.get(topic);
    if (word !== undefined && word.at < sentAt) this.#words.set(topic, { ...word, owed: "may" });
  }

  #isTakenOff(topic: string, place: Place, isCounted: boolean): void {
    const removal = this.#told.get(topic);
    if (removal !== undefined) removal.namedAt = this.#now;
    if (removal !== undefined && !removal.isMaybeOver) {
      const newest = removal.last.at(-1);
      if (newest?.log !== place.log || isNewer(place, newest))
        removal.last = isCounted ? [place] : [...removal.last, place];
      return;
    }
    const due = this.#due;
    const isSure = isCounted && removal === undefined && !this.#heard.has(topic);
    due.named.set(topic, place);
    (isSure ? due.removed : due.mayRemove).add(topic);
    const open = new Map(this.#wishes.open.map((wish) => [wish.id, wish]));
    for (const wish of this.#wishes.waiting) {
      if (wish.topic !== topic || !isMarkedFollow(wish)) continue;
      const left = open.get(wish.id);
      if (left === undefined) due.mayAnswer.add(wish.id);
      else if (isMarkedFollow(left)) (isSure ? due.ended : due.mayAnswer).add(wish.id);
    }
  }

  tells(topic: string, notice: number): boolean {
    const place = this.#due.named.get(topic);
    if (place === undefined) return false;
    this.#told.set(topic, {
      notice,
      namedAt: this.#now,
      last: [place],
      isMaybeOver: false,
    });
    this.#heard.delete(topic);
    this.#words.delete(topic);
    return true;
  }

  tellsBack(on: readonly string[], moved: readonly string[]): void {
    for (const topic of moved) this.#doubtsWord(topic, Infinity);
    for (const topic of TOPICS) {
      const removal = this.#told.get(topic);
      if (on.includes(topic)) this.#told.delete(topic);
      if (removal?.isMaybeOver && this.#due.named.has(topic)) removal.isMaybeOver = false;
    }
  }

  settlesDoubt(topic: string, isSaved: boolean): void {
    const removal = this.#told.get(topic);
    if (!this.#due.mayBeOlder.has(topic) || removal === undefined) return;
    if (isSaved) this.#told.delete(topic);
    else removal.isMaybeOver = false;
  }

  saved(id: number, off: readonly string[], now: number, moved: readonly string[] = []): void {
    for (const topic of moved)
      if (!this.#words.has(topic)) this.#words.set(topic, { owed: "may", at: now });
    for (const topic of off) {
      const removal = this.#told.get(topic);
      if (removal?.notice === id) removal.savedAt = now;
      if (removal === undefined) this.#words.set(topic, { owed: "may", at: now });
      else if (removal.notice === id) this.#words.set(topic, { owed: "yes", at: now });
    }
  }
}
