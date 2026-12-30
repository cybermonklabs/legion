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
  readonly toldAt: number;
  readonly first: Place;
  last: Place;
  savedAt?: number;
  isMaybeOver: boolean;
}

const isNewer = (one: Place, other: Place): boolean => one.log === other.log && one.seq > other.seq;

/** The topics that the service took off: when each removal is told, when it is over, and whether the service still
 * waits for the word "saved". */
export class RemovalJudge {
  readonly #wishes: WishJudge;
  #due = nothingDue();
  readonly #told = new Map<string, Removal>();
  readonly #words = new Map<string, { readonly owed: Owed; readonly at: number }>();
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

  /** The service took the topic off, and no follow waits that the host gave with its whole list. */
  isGone(topic: string, given: ReadonlySet<string>): boolean {
    return (
      this.#told.has(topic) &&
      !this.#wishes.waiting.some(
        (wish) => wish.topic === topic && wish.kind === "follow" && given.has(wish.id)
      )
    );
  }

  get isWordOwed(): boolean {
    return [...this.#words.values()].some(({ owed }) => owed === "yes");
  }

  hasWord(topic?: string): boolean {
    return topic === undefined ? this.#words.size > 0 : this.#words.has(topic);
  }

  dropsDoubtfulWords(): void {
    for (const [topic, { owed }] of this.#words) if (owed === "may") this.#words.delete(topic);
  }

  confirms({ call, at }: Sent): void {
    for (const topic of call.saved)
      if ((this.#words.get(topic)?.at ?? Infinity) < at) this.#words.delete(topic);
  }

  beats({ log_id, list_seq, taken_off }: KnownMail, at: number, adds: Adds): void {
    for (const topic of TOPICS) {
      const savedAt = this.#told.get(topic)?.savedAt;
      if (taken_off.get(CLOSED)?.includes(topic)) {
        const isAdded = adds.topics.has(topic);
        if (!isAdded || adds.isAbandoned)
          this.#isTakenOff(topic, { log: log_id, seq: list_seq ?? 0n }, !isAdded);
      } else {
        this.#heard.delete(topic);
        if (savedAt !== undefined && at > savedAt) this.#isOver(topic);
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
    const { first, last, toldAt, savedAt = Infinity, isMaybeOver } = removal;
    const newer = holds ? [first, last].filter((named) => isNewer(place, named)).length : 0;
    if (sent.since > savedAt || newer === 2 || (isAdded && sent.at > toldAt)) return "yes";
    return isAdded || isMaybeOver || sent.at > savedAt || newer === 1 ? "may" : "no";
  }

  takesIn(
    topic: string,
    over: Owed,
    how: { readonly holds: boolean; readonly isNamed: boolean; readonly place: Place }
  ): void {
    const { holds, isNamed, place } = how;
    const removal = this.#told.get(topic);
    if (holds && removal !== undefined && over === "no") this.#due.older.add(topic);
    if (holds && over === "may") this.#due.mayBeOlder.add(topic);
    if (over === "yes") this.#isOver(topic);
    else if (over === "may" && removal !== undefined) {
      removal.isMaybeOver = true;
      this.#doubtsWord(topic);
    }
    if (isNamed) this.#isTakenOff(topic, place, true);
    else this.#heard.delete(topic);
  }

  #isOver(topic: string): void {
    this.#told.delete(topic);
    this.#doubtsWord(topic);
  }

  #doubtsWord(topic: string): void {
    const word = this.#words.get(topic);
    if (word !== undefined) this.#words.set(topic, { ...word, owed: "may" });
  }

  #isTakenOff(topic: string, place: Place, isCounted: boolean): void {
    const removal = this.#told.get(topic);
    if (removal !== undefined && !removal.isMaybeOver) {
      removal.last = place;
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
      toldAt: this.#now,
      first: place,
      last: place,
      isMaybeOver: false,
    });
    this.#heard.delete(topic);
    this.#words.delete(topic);
    return true;
  }

  tellsBack(on: readonly string[]): void {
    for (const topic of TOPICS) {
      const removal = this.#told.get(topic);
      if (on.includes(topic) && removal !== undefined) this.#isOver(topic);
      if (removal?.isMaybeOver && this.#due.named.has(topic)) removal.isMaybeOver = false;
    }
  }

  /** The saved list shows how the library took a list that may be older than the removal. */
  settlesDoubt(topic: string, isSaved: boolean): void {
    const removal = this.#told.get(topic);
    if (!this.#due.mayBeOlder.has(topic) || removal === undefined) return;
    if (isSaved) this.#isOver(topic);
    else removal.isMaybeOver = false;
  }

  saved(id: number, off: readonly string[], now: number): void {
    for (const topic of off) {
      const removal = this.#told.get(topic);
      if (removal?.notice === id) removal.savedAt = now;
      if (removal === undefined) this.#words.set(topic, { owed: "may", at: now });
      else if (removal.notice === id) this.#words.set(topic, { owed: "yes", at: now });
    }
  }
}
