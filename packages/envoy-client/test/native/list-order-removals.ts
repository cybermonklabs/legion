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
  readonly #moved = new Map<string, Set<number> | "saved">();
  #movedBefore = new Set<string>();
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
    this.#movedBefore = new Set([...this.#movedBefore, ...this.#moved.keys()]);
    this.#told.clear();
    this.#words.clear();
    this.#moved.clear();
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
    return this.owedWords.length > 0;
  }

  hasWord(topic?: string): boolean {
    return topic === undefined ? this.#words.size > 0 : this.#words.has(topic);
  }

  /** By rule 25 a topic that the host has ended since goes out in `remove` instead. */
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

  /** By rule 25 a topic that a move added is told with each answer until the host has saved it, and not after. */
  moves(topics: readonly string[]): void {
    for (const topic of topics) {
      const told = this.#moved.get(topic);
      if (told === "saved") continue;
      const isEnded = this.#wishes.newest(topic)?.kind === "unfollow";
      const isMaybe = told !== undefined || isEnded || this.#movedBefore.has(topic);
      (isMaybe ? this.#due.mayMove : this.#due.moved).add(topic);
    }
  }

  tellsMove(topic: string, notice: number): void {
    const told = this.#moved.get(topic);
    if (told !== "saved") this.#moved.set(topic, new Set([...(told ?? []), notice]));
  }

  /** By rule 10 the answer ends the word only for a notice that the host had saved before its try went out. */
  confirms({ call, at }: Sent): void {
    for (const topic of call.saved)
      if ((this.#words.get(topic)?.at ?? Infinity) < at) {
        this.#words.delete(topic);
        this.#moved.delete(topic);
        this.#movedBefore.delete(topic);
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
        if (!isAdded || adds.isAbandoned)
          this.#isTakenOff(topic, { log: log_id, seq: list_seq ?? 0n }, isCounted && !isAdded);
      } else {
        this.#heard.delete(topic);
        if (isCounted && savedAt !== undefined && at > savedAt) this.#told.delete(topic);
        if (isCounted && !this.#moved.has(topic)) this.#doubtsWord(topic, at);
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
    const { last, savedAt = Infinity, isMaybeOver } = removal;
    if (isAdded || sent.at > savedAt || (holds && isNewer(place, last))) return "yes";
    return isMaybeOver ? "may" : "no";
  }

  takesIn(
    topic: string,
    over: Owed,
    how: {
      readonly holds: boolean;
      readonly isNamed: boolean;
      readonly isAdded: boolean;
      readonly place: Place;
      readonly sent: Sent;
    }
  ): void {
    const { holds, isNamed, isAdded, place, sent } = how;
    const removal = this.#told.get(topic);
    if (holds && removal !== undefined && over === "no") this.#due.older.add(topic);
    if (holds && over === "may") this.#due.mayBeOlder.add(topic);
    if (over === "yes") this.#told.delete(topic);
    else if (over === "may" && removal !== undefined) removal.isMaybeOver = true;
    const isMoved = this.#moved.has(topic) && !isAdded && !sent.call.remove.includes(topic);
    if (isNamed) this.#isTakenOff(topic, place, true);
    else {
      this.#heard.delete(topic);
      if (!isMoved) this.#doubtsWord(topic, sent.at);
    }
  }

  /** By rule 10 the word is owed until the service names the topic no more, in an answer that is newer than its save. */
  #doubtsWord(topic: string, sentAt: number): void {
    const word = this.#words.get(topic);
    if (word !== undefined && word.at < sentAt) this.#words.set(topic, { ...word, owed: "may" });
  }

  #isTakenOff(topic: string, place: Place, isCounted: boolean): void {
    const removal = this.#told.get(topic);
    if (removal !== undefined && !removal.isMaybeOver) {
      if (isNewer(place, removal.last)) removal.last = place;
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
      last: place,
      isMaybeOver: false,
    });
    this.#heard.delete(topic);
    this.#words.delete(topic);
    this.#moved.delete(topic);
    return true;
  }

  tellsBack(on: readonly string[]): void {
    for (const topic of TOPICS) {
      const removal = this.#told.get(topic);
      if (on.includes(topic)) this.#told.delete(topic);
      if (removal?.isMaybeOver && this.#due.named.has(topic)) removal.isMaybeOver = false;
    }
  }

  /** The saved list shows how the library took a list that may be older than the removal. */
  settlesDoubt(topic: string, isSaved: boolean): void {
    const removal = this.#told.get(topic);
    if (!this.#due.mayBeOlder.has(topic) || removal === undefined) return;
    if (isSaved) this.#told.delete(topic);
    else removal.isMaybeOver = false;
  }

  saved(id: number, off: readonly string[], now: number, moved: readonly string[] = []): void {
    for (const topic of moved) {
      const told = this.#moved.get(topic);
      if (told === undefined || told === "saved" || !told.has(id)) continue;
      this.#moved.set(topic, "saved");
      this.#words.set(topic, { owed: "yes", at: now });
    }
    for (const topic of off) {
      const removal = this.#told.get(topic);
      if (removal?.notice === id) removal.savedAt = now;
      if (removal === undefined) this.#words.set(topic, { owed: "may", at: now });
      else if (removal.notice === id) this.#words.set(topic, { owed: "yes", at: now });
    }
  }
}
