import type { SessionTopicRefusal } from "@legion/contracts/envoy-native";
import type { NewsEntry, SessionNews, TopicChange } from "../../src/native/session-news";
import {
  type Due,
  type Fault,
  mayTell,
  mustTell,
  nothingDue,
  type Sent,
  type Stored,
} from "./list-order-facts";
import { unmarked } from "./list-order-host";

export const isMarkedFollow = ({ kind, wasFollowed }: TopicChange): boolean =>
  kind === "follow" && wasFollowed === true;

interface Unsaved {
  readonly off: readonly string[];
  readonly back: readonly string[];
}

/** The wishes that this save leaves: it ends a marked follow of a topic that is off, and takes the mark where one is back. */
const leftBy = (wishes: readonly TopicChange[], { off, back }: Unsaved): readonly TopicChange[] =>
  wishes
    .filter((wish) => !(isMarkedFollow(wish) && off.includes(wish.topic)))
    .map((wish) => unmarked(wish, back));

const isSame = (one: SessionTopicRefusal, other: SessionTopicRefusal): boolean =>
  one.topic === other.topic && one.reason === other.reason && one.instead === other.instead;

/** The waiting changes of the host and the refusals: what ends each, and what the host has to hear of it. */
export class WishJudge {
  readonly #fault: Fault;
  #due = nothingDue();
  #wishes: readonly TopicChange[] = [];
  readonly #settled = new Set<string>();
  readonly #unsaved = new Map<number, Unsaved>();
  readonly #refusals = new Map<number, readonly SessionTopicRefusal[]>();

  constructor(fault: Fault) {
    this.#fault = fault;
  }

  begins(due: Due): void {
    this.#due = due;
  }

  starts(changes: readonly TopicChange[]): void {
    this.#wishes = changes;
    this.#settled.clear();
    this.#unsaved.clear();
    this.#refusals.clear();
  }

  get isRemovalWaiting(): boolean {
    return [...this.#unsaved.values()].some(({ off }) => off.length > 0);
  }

  /** The waiting changes as they will stand once each save that is on its way is through. */
  get open(): readonly TopicChange[] {
    return [...this.#unsaved.values()].reduce(leftBy, this.waiting);
  }

  get waiting(): readonly TopicChange[] {
    return this.#wishes.filter(({ id }) => !this.#settled.has(id));
  }

  newest(topic: string): TopicChange | undefined {
    return this.open.filter((wish) => wish.topic === topic).at(-1);
  }

  isRemovalUnsaved(topic: string): boolean {
    return [...this.#unsaved.values()].some(({ off }) => off.includes(topic));
  }

  get isOwed(): boolean {
    return this.open.some(
      ({ topic }) => this.newest(topic)?.kind === "unfollow" || !this.isRemovalUnsaved(topic)
    );
  }

  wants(word: TopicChange): void {
    this.#wishes = [...this.#wishes, word];
  }

  gives(words: readonly TopicChange[]): void {
    const made = words.filter(({ id }) => !this.#wishes.some((wish) => wish.id === id));
    this.#wishes = [...made, ...this.#wishes];
  }

  refuses(topic: string, sent: Sent): void {
    this.#settle(topic, sent.wishes);
    this.#due.refused.add(topic);
  }

  settles({ call, wishes, given }: Sent, { later, refused }: Stored, explained: Set<string>): void {
    const isRemembered = call.whole && call.base !== null;
    const carried = call.whole ? given : wishes;
    const isCarried = ({ id }: TopicChange): boolean => carried.has(id) || wishes.has(id);
    const waits = new Set(later?.topics);
    for (const topic of waits) explained.add(topic);
    for (const refusal of refused) {
      explained.add(refusal.topic);
      this.#due.refusals.set(refusal.topic, refusal);
      const isWaiting = [...this.#refusals.values()].flat().some((old) => isSame(old, refusal));
      const isOfWish =
        !isRemembered && this.open.some((wish) => wish.topic === refusal.topic && isCarried(wish));
      if (isOfWish || !isWaiting) this.#due.refused.add(refusal.topic);
    }
    if (isRemembered) {
      for (const topic of waits) if (this.newest(topic) === undefined) this.#due.created.add(topic);
      return;
    }
    for (const topic of [...call.add, ...call.remove]) {
      if (this.open.some((wish) => wish.topic === topic && isCarried(wish))) explained.add(topic);
      if (waits.has(topic)) continue;
      this.#settle(topic, carried);
      for (const wish of this.waiting)
        if (wish.topic === topic && isCarried(wish)) this.#due.mayAnswer.add(wish.id);
    }
    if (call.whole)
      for (const { id, topic, kind } of this.open)
        if (kind === "unfollow" && !call.add.includes(topic) && carried.has(id))
          this.#due.mayAnswer.add(id);
  }

  #settle(topic: string, sent: ReadonlySet<string>): void {
    for (const wish of this.open)
      if (wish.topic === topic && sent.has(wish.id)) {
        this.#due.answered.add(wish.id);
        this.#settled.add(wish.id);
      }
  }

  hears({ id, news }: NewsEntry, off: readonly string[]): void {
    this.#wishes = [...(news.changes ?? []), ...this.#wishes];
    for (const answered of news.answered) this.#settled.add(answered);
    const followed = new Set(news.list?.topics);
    for (const [before, refused] of this.#refusals)
      this.#refusals.set(
        before,
        refused.filter(({ topic }) => !followed.has(topic))
      );
    this.#unsaved.set(id, { off, back: news.takenOn.map(({ topic }) => topic) });
    this.#refusals.set(id, news.refused);
  }

  compares(all: readonly SessionNews[]): void {
    const due = this.#due;
    const refused = all.flatMap((news) => news.refused.map(({ topic }) => topic));
    const answered = all.flatMap((news) => news.answered);
    const made = all.flatMap(({ changes = [] }) => changes.map(({ topic }) => topic));
    mustTell(this.#fault, "rule 10: a refused topic is", refused, due.refused);
    mayTell(this.#fault, "rule 10: a topic is told as refused", refused, due.refused);
    for (const told of all.flatMap((news) => news.refused))
      if (!isSame(told, due.refusals.get(told.topic) ?? told))
        this.#fault("rule 10: a refusal is told in other words than those of the service");
    mustTell(this.#fault, "rule 7: an answered wish is", answered, due.answered);
    mustTell(
      this.#fault,
      "rule 10: the end of a marked follow with its removal is",
      answered,
      due.ended
    );
    mayTell(this.#fault, "rule 7: a wish is told as answered", answered, [
      ...due.answered,
      ...due.ended,
      ...due.mayAnswer,
      ...this.#settled,
    ]);
    mustTell(this.#fault, "rule 7: the wish for a topic that has to wait is", made, due.created);
    mayTell(this.#fault, "rule 7: a wish for a topic that has to wait is told", made, due.created);
  }

  /** The topics of the wishes that end with this save. */
  saved(
    { id, news }: NewsEntry,
    off: readonly string[],
    back: readonly string[]
  ): readonly string[] {
    const answered = this.#wishes.filter((wish) => news.answered.includes(wish.id));
    this.#unsaved.delete(id);
    this.#refusals.delete(id);
    this.#wishes = leftBy(this.#wishes, { off, back });
    return answered.map(({ topic }) => topic);
  }
}
