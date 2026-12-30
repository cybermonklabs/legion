import type { SessionTopicRefusal } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry, SessionNews, TopicChange } from "../../src/native/session-news";
import {
  type Carried,
  type Due,
  type Fault,
  mayTell,
  mustTell,
  nothingDue,
  type Sent,
  type Stored,
  type Wait,
} from "./list-order-facts";
import { unmarked } from "./list-order-host";

export const isMarkedFollow = ({ kind, wasFollowed }: TopicChange): boolean =>
  kind === "follow" && wasFollowed === true;

interface Unsaved {
  readonly off: readonly string[];
  readonly back: readonly string[];
}

const leftBy = (wishes: readonly TopicChange[], { off, back }: Unsaved): readonly TopicChange[] =>
  wishes
    .filter((wish) => !(isMarkedFollow(wish) && off.includes(wish.topic)))
    .map((wish) => unmarked(wish, back));

const SECOND = 1_000;
const DAY = 86_400_000;
const named = (ms: number): number => Math.min(DAY, Math.max(SECOND, ms));

const isSame = (one: SessionTopicRefusal, other: SessionTopicRefusal): boolean =>
  one.topic === other.topic && one.reason === other.reason && one.instead === other.instead;

export class WishJudge {
  readonly #fault: Fault;
  #due = nothingDue();
  #wishes: readonly TopicChange[] = [];
  readonly #settled = new Set<string>();
  readonly #unsaved = new Map<number, Unsaved>();
  readonly #refusals = new Map<number, readonly SessionTopicRefusal[]>();
  readonly #waits = new Map<string, Wait>();
  #clock = 0;

  constructor(fault: Fault) {
    this.#fault = fault;
  }

  begins(due: Due, clock: number): void {
    this.#due = due;
    this.#clock = clock;
  }

  at(clock: number): void {
    this.#clock = clock;
  }

  starts(changes: readonly TopicChange[]): void {
    this.#wishes = changes;
    this.#settled.clear();
    this.#unsaved.clear();
    this.#refusals.clear();
    this.#waits.clear();
  }

  get isRemovalWaiting(): boolean {
    return [...this.#unsaved.values()].some(({ off }) => off.length > 0);
  }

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

  #goes(by: (wait: Wait) => number): boolean {
    return this.open.some(({ topic }) => {
      if (this.newest(topic)?.kind === "unfollow") return true;
      const wait = this.#waits.get(topic);
      return !this.isRemovalUnsaved(topic) && (wait === undefined || this.#clock >= by(wait));
    });
  }
  get isOwed(): boolean {
    return this.#goes(({ to }) => to);
  }
  get mayGo(): boolean {
    return this.#goes(({ from }) => from);
  }

  hasWait(topic: string): boolean {
    return this.#waits.has(topic);
  }

  hasToWait(topic: string): boolean {
    return this.#clock < (this.#waits.get(topic)?.from ?? 0);
  }

  get waitsFor(): number {
    const ends = [...this.#waits].flatMap(([topic, { to }]) =>
      this.newest(topic)?.kind === "follow" ? [to - this.#clock] : []
    );
    return Math.max(0, ...ends);
  }

  wants(word: TopicChange): void {
    this.#wishes = [...this.#wishes, word];
    if (word.kind === "unfollow") this.#waits.delete(word.topic);
  }

  gives(words: readonly TopicChange[]): void {
    const made = words.filter(({ id }) => !this.#wishes.some((wish) => wish.id === id));
    this.#wishes = [...made, ...this.#wishes];
  }

  carries(
    { add, remove, whole, base }: ListCall,
    last?: Sent,
    given?: ReadonlySet<string>
  ): Carried {
    const wishes = new Set<string>();
    const newer = new Set<string>();
    const takes = (kind: TopicChange["kind"], topic: string, before?: readonly string[]): void => {
      const words = this.waiting.filter((wish) => wish.topic === topic);
      const isOwn = (wish: TopicChange): boolean =>
        wish.kind === kind && (given === undefined || !whole || given.has(wish.id));
      const index = words.map(isOwn).lastIndexOf(true);
      const own = words.slice(0, index + 1);
      const isRepeated = before?.includes(topic) === true;
      for (const { id } of own) (!isRepeated || last?.wishes.has(id) ? wishes : newer).add(id);
    };
    if (whole && base !== null) return { wishes, newer };
    for (const topic of add) takes("follow", topic, last?.call.add);
    for (const topic of remove) takes("unfollow", topic, last?.call.remove);
    return { wishes, newer };
  }

  refuses(topic: string, sent: Sent): void {
    this.#settle(topic, sent.wishes);
    this.#due.refused.add(topic);
  }

  settles(
    { call, wishes, newer }: Sent,
    { later, refused }: Stored,
    explained: Set<string>,
    hasSaved: (topic: string) => boolean
  ): void {
    const isRemembered = call.whole && call.base !== null;
    const waits = new Set(later?.topics);
    for (const [topic, wait] of [...this.#waits].filter(([one]) => call.add.includes(one)))
      if (isRemembered) this.#waits.set(topic, { ...wait, from: this.#clock });
      else this.#waits.delete(topic);
    for (const topic of waits) {
      explained.add(topic);
      const ms = named(later?.retry_after_ms ?? 0);
      const isEnded = this.waiting.some(
        (wish) => wish.topic === topic && wish.kind === "unfollow" && !wishes.has(wish.id)
      );
      const { from, to } = this.#waits.get(topic) ?? { from: 0, to: 0 };
      this.#waits.set(topic, {
        from: Math.max(from, this.#clock + (isEnded ? 0 : ms)),
        to: Math.max(to, this.#clock + Math.min(DAY, ms * 1.25)),
      });
    }
    for (const refusal of refused) {
      explained.add(refusal.topic);
      this.#due.refusals.set(refusal.topic, refusal);
      const isWaiting = [...this.#refusals.values()].flat().some((old) => isSame(old, refusal));
      const isOfWish = this.open.some(
        (wish) => wish.topic === refusal.topic && wishes.has(wish.id)
      );
      if (isOfWish || !isWaiting) this.#due.refused.add(refusal.topic);
    }
    for (const topic of waits) {
      const isUnasked = !call.add.includes(topic) || (isRemembered && hasSaved(topic));
      if (isUnasked && this.newest(topic) === undefined) this.#due.created.add(topic);
    }
    if (isRemembered) return;
    for (const topic of [...call.add, ...call.remove]) {
      const carried = this.waiting.filter((wish) => wish.topic === topic && wishes.has(wish.id));
      if (this.open.some(({ id }) => carried.some((wish) => wish.id === id))) explained.add(topic);
      if (waits.has(topic)) continue;
      for (const { id } of carried) this.#due.mayAnswer.add(id);
      for (const wish of this.waiting)
        if (wish.topic === topic && newer.has(wish.id)) this.#due.mayAnswer.add(wish.id);
      this.#settle(topic, wishes);
    }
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

  compares(all: readonly SessionNews[], own: SessionNews | undefined): void {
    const due = this.#due;
    const before = own === undefined ? [] : all.slice(0, all.indexOf(own));
    if (before.some((news) => news.answered.some((id) => due.answered.has(id))))
      this.#fault("rule 7: a wish is told as answered before the list of its answer is saved");
    if (all.some((news) => news !== own && (news.changes?.length ?? 0) > 0))
      this.#fault("rule 7: a wish for a topic that has to wait is not saved with its list");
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
