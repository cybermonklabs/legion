import type {
  SessionList,
  SessionListResult,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry, SessionNews, TopicChange } from "../../src/native/session-news";
import { ELSEWHERE, type ListHost, takenOffByService, unmarked } from "./list-order-host";
import { CLOSED, type KnownMail, TOPICS } from "./list-order-service";

/** Where the rules leave it open what the library does, "may" takes either. */
export type Owed = "no" | "may" | "yes";

/** One try of a `list` call: when it went, and when the first try of its call went. */
export interface Sent {
  readonly call: ListCall;
  readonly at: number;
  readonly since: number;
  readonly wishes: ReadonlySet<string>;
  readonly given: ReadonlySet<string>;
}

/** The topics that the call adds that is out, and whether a sign-in is owed since that takes its place. */
export interface Adds {
  readonly topics: ReadonlySet<string>;
  readonly isAbandoned: boolean;
}

export interface Taking {
  readonly sent: Sent;
  readonly stored?: Extract<SessionListResult, { readonly status: "stored" }>;
  readonly isAddBack?: boolean;
  readonly isUnknown?: boolean;
}

interface Place {
  readonly log: string;
  readonly seq: bigint;
}

interface Removal {
  readonly notice: number;
  readonly toldAt: number;
  readonly first: Place;
  last: Place;
  savedAt?: number;
  isMaybeOver: boolean;
}

interface Due {
  list?: SessionList;
  readonly answered: Set<string>;
  readonly ended: Set<string>;
  readonly mayAnswer: Set<string>;
  readonly restored: Set<string>;
  readonly mayRestore: Set<string>;
  readonly added: Set<string>;
  readonly mayAdd: Set<string>;
  readonly left: Set<string>;
  readonly mayLeave: Set<string>;
  readonly removed: Set<string>;
  readonly mayRemove: Set<string>;
  readonly refused: Set<string>;
  readonly refusals: Map<string, SessionTopicRefusal>;
  readonly created: Set<string>;
  readonly older: Set<string>;
  readonly mayBeOlder: Set<string>;
  readonly addedIfSaved: Set<string>;
  readonly named: Map<string, Place>;
}

const nothingDue = (): Due => ({
  answered: new Set(),
  ended: new Set(),
  mayAnswer: new Set(),
  restored: new Set(),
  mayRestore: new Set(),
  added: new Set(),
  mayAdd: new Set(),
  left: new Set(),
  mayLeave: new Set(),
  removed: new Set(),
  mayRemove: new Set(),
  refused: new Set(),
  refusals: new Map(),
  created: new Set(),
  older: new Set(),
  mayBeOlder: new Set(),
  addedIfSaved: new Set(),
  named: new Map(),
});

const isMarkedFollow = ({ kind, wasFollowed }: TopicChange): boolean =>
  kind === "follow" && wasFollowed === true;
const isSame = (one: SessionTopicRefusal, other: SessionTopicRefusal): boolean =>
  one.topic === other.topic && one.reason === other.reason && one.instead === other.instead;
const isNewer = (one: Place, other: Place): boolean => one.log === other.log && one.seq > other.seq;

/** Rule 10 and the wishes of rule 7: what the host has to hear of each topic, and when a waiting change ends. */
export class TopicJudge {
  readonly #fault: (what: string) => void;
  readonly #host: ListHost;
  #due = nothingDue();
  #known?: Place & { readonly topics: readonly string[] };
  #wishes: readonly TopicChange[] = [];
  readonly #settled = new Set<string>();
  readonly #told = new Map<string, Removal>();
  readonly #unsaved = new Map<number, readonly string[]>();
  readonly #refusals = new Map<number, readonly SessionTopicRefusal[]>();
  readonly #restoring = new Set<string>();
  readonly #words = new Map<string, { readonly owed: Owed; readonly at: number }>();
  #heard = new Set<string>();
  readonly #unproved = new Set<string>();
  #isForgotten = false;
  #now = 0;

  constructor(host: ListHost, fault: (what: string) => void) {
    this.#host = host;
    this.#fault = fault;
    this.#reads();
  }

  begins(now: number): void {
    this.#due = nothingDue();
    this.#now = now;
  }

  /** A program knows only what stands on the disk, and not which removal was told. */
  starts(): void {
    const told = [...this.#told].filter(([, { savedAt }]) => savedAt !== undefined);
    this.#heard = new Set([...this.#heard, ...told.map(([topic]) => topic)]);
    this.#settled.clear();
    this.#told.clear();
    this.#unsaved.clear();
    this.#refusals.clear();
    this.#restoring.clear();
    this.#words.clear();
    this.#reads();
  }

  #reads(): void {
    const { savedList, changes } = this.#host.disk;
    this.#known =
      savedList === undefined
        ? undefined
        : { log: savedList.at.logId, seq: savedList.at.listSeq, topics: savedList.topics };
    this.#wishes = changes;
    this.#isForgotten = false;
  }

  get known(): (Place & { readonly topics: readonly string[] }) | undefined {
    return this.#known;
  }

  get isTelling(): boolean {
    return this.#told.size > 0 || this.#unsaved.size > 0;
  }

  /** The waiting changes, without the marked follows that end with a save that is on its way. */
  get open(): readonly TopicChange[] {
    return this.waiting.filter(
      (wish) => !(isMarkedFollow(wish) && this.isRemovalUnsaved(wish.topic))
    );
  }

  get waiting(): readonly TopicChange[] {
    return this.#wishes.filter(({ id }) => !this.#settled.has(id));
  }

  newest(topic: string): TopicChange | undefined {
    return this.open.filter((wish) => wish.topic === topic).at(-1);
  }

  isRemovalUnsaved(topic: string): boolean {
    return [...this.#unsaved.values()].some((topics) => topics.includes(topic));
  }

  /** The service took the topic off, and no follow waits that the host gave with its whole list. */
  isGone(topic: string, given: ReadonlySet<string>): boolean {
    return (
      this.#told.has(topic) &&
      !this.waiting.some(
        (wish) => wish.topic === topic && wish.kind === "follow" && given.has(wish.id)
      )
    );
  }

  get isWishOwed(): boolean {
    return this.open.some(
      ({ topic }) => this.newest(topic)?.kind === "unfollow" || !this.isRemovalUnsaved(topic)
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

  wants(word: TopicChange): void {
    this.#wishes = [...this.#wishes, word];
    this.#unproved.delete(word.topic);
  }

  gives(words: readonly TopicChange[]): void {
    const made = words.filter(({ id }) => !this.#wishes.some((wish) => wish.id === id));
    this.#wishes = [...made, ...this.#wishes];
  }

  forgetsAll(): void {
    if (this.#known !== undefined) this.#known = { ...this.#known, topics: [] };
    this.#isForgotten = true;
  }

  refuses(topic: string, sent: Sent): void {
    this.#settle(topic, sent.wishes);
    this.#due.refused.add(topic);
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

  takesIn(list: SessionList, how: Taking): void {
    const { sent, stored, isAddBack = false, isUnknown = false } = how;
    const place = { log: list.log_id, seq: list.list_seq };
    const named = new Set(list.taken_off.get(CLOSED));
    const explained = new Set(named);
    this.#due.list = list;
    if (stored !== undefined) {
      this.#settlesCall(sent, stored, explained);
      for (const topic of sent.call.saved)
        if ((this.#words.get(topic)?.at ?? Infinity) < sent.at) this.#words.delete(topic);
    }
    for (const topic of TOPICS) {
      const holds = list.topics.includes(topic);
      const isAdded = stored !== undefined && sent.call.add.includes(topic);
      const over = named.has(topic) ? "no" : this.#overBy(topic, { holds, isAdded, place, sent });
      if (isAddBack && !holds && !explained.has(topic)) this.#comesBack(topic, isUnknown);
      this.#compares(topic, {
        holds,
        isExplained: explained.has(topic),
        isNews: over === "no" && this.#told.has(topic) ? "no" : over === "may" ? "may" : "yes",
      });
      const removal = this.#told.get(topic);
      if (holds && removal !== undefined && over === "no") this.#due.older.add(topic);
      if (holds && over === "may") this.#due.mayBeOlder.add(topic);
      if (over === "yes") this.#isOver(topic);
      else if (over === "may" && removal !== undefined) {
        removal.isMaybeOver = true;
        this.#doubtsWord(topic);
      }
      if (named.has(topic)) this.#isTakenOff(topic, place, true);
      else this.#heard.delete(topic);
    }
    if (this.#known === undefined)
      for (const topic of TOPICS)
        if (
          list.topics.includes(topic) !== this.#host.follows.has(topic) &&
          this.newest(topic) === undefined
        )
          this.#unproved.add(topic);
    this.#known = { ...place, topics: list.topics.filter((topic) => !this.#due.older.has(topic)) };
  }

  #settlesCall(
    { call, wishes, given }: Sent,
    { later, refused }: Extract<SessionListResult, { readonly status: "stored" }>,
    explained: Set<string>
  ): void {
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

  #had(topic: string): boolean | undefined {
    return this.#known?.topics.includes(topic);
  }

  #overBy(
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

  #isOver(topic: string): void {
    this.#told.delete(topic);
    this.#doubtsWord(topic);
  }

  #doubtsWord(topic: string): void {
    const word = this.#words.get(topic);
    if (word !== undefined) this.#words.set(topic, { ...word, owed: "may" });
  }

  #comesBack(topic: string, isUnknown: boolean): void {
    if (this.newest(topic)?.kind !== "follow" || this.#restoring.has(topic)) return;
    const had = this.#had(topic);
    const isMarked = this.open.some((wish) => wish.topic === topic && isMarkedFollow(wish));
    if (!isMarked && had !== true) return;
    if (isUnknown) {
      this.#due.mayRestore.add(topic);
      this.#due.mayLeave.add(topic);
    } else this.#due.restored.add(topic);
  }

  #compares(
    topic: string,
    how: { readonly holds: boolean; readonly isExplained: boolean; readonly isNews: Owed }
  ): void {
    const { holds, isExplained, isNews } = how;
    const due = this.#due;
    const had = this.#had(topic);
    const wish = this.newest(topic);
    if (wish !== undefined) {
      if (wish.kind === "unfollow" && holds && had !== true && isNews !== "no")
        due.mayAdd.add(topic);
      if (wish.kind === "follow" && !holds && had === true) due.mayLeave.add(topic);
      return;
    }
    const isHeardGone = this.#told.has(topic) || this.#isForgotten;
    if (isExplained || (had === undefined && !isHeardGone)) return;
    if (!holds && had) due.left.add(topic);
    if (!holds || isNews === "no" || had) return;
    (isNews === "may" ? due.addedIfSaved : due.added).add(topic);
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
    const open = new Set(this.open);
    for (const wish of this.waiting)
      if (wish.topic === topic && isMarkedFollow(wish))
        (isSure && open.has(wish) ? due.ended : due.mayAnswer).add(wish.id);
  }

  hears(fresh: readonly NewsEntry[]): {
    readonly own?: NewsEntry;
    readonly isRestored: boolean;
  } {
    const due = this.#due;
    const own = fresh.find(({ news }) => news.list !== undefined);
    const at = own?.news.list?.at;
    if (due.list !== undefined && own === undefined)
      this.#fault("rule 7: a list that was taken in is not given to the host");
    if (due.list === undefined && own !== undefined)
      this.#fault("rule 7: a list is taken in, though it does not count now");
    if (at !== undefined && due.list !== undefined)
      if (at.logId !== due.list.log_id || at.listSeq !== due.list.list_seq)
        this.#fault("rule 7: a list is saved under another number than its own");
    const all = fresh.map(({ news }) => news);
    const words = own === undefined ? all : [own.news];
    const on = words.flatMap(({ takenOn }) => takenOn.map(({ topic }) => topic));
    if (own?.news.list !== undefined && due.list !== undefined)
      this.#comparesList(own.news.list, due.list, on);
    this.#comparesTopics(on, words);
    this.#comparesWishes(all);
    for (const { id, news } of fresh) {
      const off = takenOffByService(news);
      this.#wishes = [...(news.changes ?? []), ...this.#wishes];
      for (const answered of news.answered) this.#settled.add(answered);
      if (off.length > 0) this.#unsaved.set(id, off);
      this.#refusals.set(id, news.refused);
      for (const topic of off) this.#isTold(topic, id);
    }
    for (const topic of TOPICS) {
      const removal = this.#told.get(topic);
      if (on.includes(topic) && removal !== undefined) this.#isOver(topic);
      if (removal?.isMaybeOver && due.named.has(topic)) removal.isMaybeOver = false;
    }
    const back = on.filter((topic) => due.restored.has(topic) || due.mayRestore.has(topic));
    for (const topic of back) this.#restoring.add(topic);
    return { ...(own === undefined ? {} : { own }), isRestored: back.length > 0 };
  }

  #isTold(topic: string, notice: number): void {
    const place = this.#due.named.get(topic);
    if (place === undefined) return;
    this.#told.set(topic, {
      notice,
      toldAt: this.#now,
      first: place,
      last: place,
      isMaybeOver: false,
    });
    this.#heard.delete(topic);
    this.#words.delete(topic);
    if (this.#known !== undefined)
      this.#known = { ...this.#known, topics: this.#known.topics.filter((one) => one !== topic) };
  }

  #comparesList(
    saved: NonNullable<SessionNews["list"]>,
    list: SessionList,
    on: readonly string[]
  ): void {
    const due = this.#due;
    for (const topic of TOPICS) {
      const isSaved = saved.topics.includes(topic);
      if (isSaved && !list.topics.includes(topic))
        this.#fault("rule 7: a list is saved with a topic that it lacks");
      if (isSaved && due.older.has(topic))
        this.#fault("rule 10: an older list is saved with a topic whose removal is told");
      const isLeftOut = due.older.has(topic) || due.mayBeOlder.has(topic);
      if (!isSaved && list.topics.includes(topic) && !isLeftOut)
        this.#fault("rule 7: a list is saved without a topic that it has");
      if (due.addedIfSaved.has(topic) && isSaved !== on.includes(topic))
        this.#fault(
          "rule 10: a topic is back in the saved list without a word, or told without it"
        );
      if (isSaved !== saved.leavesOut.some((gap) => gap.topic === topic))
        this.#fault("rule 10: what a topic leaves out is not saved with the topic");
      const removal = this.#told.get(topic);
      if (!due.mayBeOlder.has(topic) || removal === undefined) continue;
      if (isSaved) this.#isOver(topic);
      else removal.isMaybeOver = false;
    }
    if (this.#known !== undefined) this.#known = { ...this.#known, topics: saved.topics };
  }

  #comparesTopics(on: readonly string[], words: readonly SessionNews[]): void {
    const due = this.#due;
    const off = words.flatMap(({ takenOff }) => takenOff);
    const left = off.filter(({ reason }) => reason === ELSEWHERE).map(({ topic }) => topic);
    const removed = off.filter(({ reason }) => reason !== ELSEWHERE).map(({ topic }) => topic);
    if (on.some((topic) => this.#restoring.has(topic)))
      this.#fault("rule 10: a restored topic is told twice for one loss");
    this.#must("rule 10: a restored topic is", on, due.restored);
    this.#must("rule 10: a topic that another program added is", on, due.added);
    this.#may("rule 10: a topic is told as followed", on, [
      ...due.restored,
      ...due.added,
      ...due.mayRestore,
      ...due.mayAdd,
      ...due.addedIfSaved,
    ]);
    this.#must("rule 10: a topic that another program ended is", left, due.left);
    this.#may("rule 10: a topic that another program ended is told", left, [
      ...due.left,
      ...due.mayLeave,
    ]);
    this.#must("rule 10: a removal by the service is", removed, due.removed);
    this.#may("rule 10: a removal by the service is told", removed, [
      ...due.removed,
      ...due.mayRemove,
    ]);
    if (
      words.some(({ takenOn, takenOff }) =>
        takenOn.some(({ topic }) => takenOff.some((other) => other.topic === topic))
      )
    )
      this.#fault("rule 10: one save tells a topic as back and as gone");
  }

  #comparesWishes(all: readonly SessionNews[]): void {
    const due = this.#due;
    const refused = all.flatMap((news) => news.refused.map(({ topic }) => topic));
    const answered = all.flatMap((news) => news.answered);
    const made = all.flatMap(({ changes = [] }) => changes.map(({ topic }) => topic));
    this.#must("rule 10: a refused topic is", refused, due.refused);
    this.#may("rule 10: a topic is told as refused", refused, due.refused);
    for (const told of all.flatMap((news) => news.refused))
      if (!isSame(told, due.refusals.get(told.topic) ?? told))
        this.#fault("rule 10: a refusal is told in other words than those of the service");
    this.#must("rule 7: an answered wish is", answered, due.answered);
    this.#must("rule 10: the end of a marked follow with its removal is", answered, due.ended);
    this.#may("rule 7: a wish is told as answered", answered, [
      ...due.answered,
      ...due.ended,
      ...due.mayAnswer,
      ...this.#settled,
    ]);
    this.#must("rule 7: the wish for a topic that has to wait is", made, due.created);
    this.#may("rule 7: a wish for a topic that has to wait is told", made, due.created);
  }

  #must(what: string, told: readonly string[], due: ReadonlySet<string>): void {
    if ([...due].some((one) => !told.includes(one))) this.#fault(`${what} not told`);
  }

  #may(what: string, told: readonly string[], due: Iterable<string>): void {
    const allowed = new Set(due);
    if (told.some((one) => !allowed.has(one))) this.#fault(`${what} without a cause`);
    if (new Set(told).size < told.length) this.#fault(`${what} twice`);
  }

  saved({ id, news }: NewsEntry, now: number): void {
    const off = takenOffByService(news);
    const back = news.takenOn.map(({ topic }) => topic);
    const answered = this.#wishes.filter((wish) => news.answered.includes(wish.id));
    this.#unsaved.delete(id);
    this.#refusals.delete(id);
    for (const topic of off) {
      const removal = this.#told.get(topic);
      if (removal?.notice === id) removal.savedAt = now;
      if (removal === undefined) this.#words.set(topic, { owed: "may", at: now });
      else if (removal.notice === id) this.#words.set(topic, { owed: "yes", at: now });
    }
    this.#wishes = this.#wishes
      .filter((wish) => !(isMarkedFollow(wish) && off.includes(wish.topic)))
      .map((wish) => unmarked(wish, back));
    for (const topic of back) this.#restoring.delete(topic);
    for (const { topic } of [...answered, ...news.takenOff, ...news.refused, ...news.takenOn])
      this.#unproved.delete(topic);
  }

  /** In the end the host knows the list in force, and the service waits for no word of it. */
  agrees(
    inForce: { readonly topics: readonly string[]; readonly off: readonly string[] },
    when: string
  ): void {
    const { follows, disk } = this.#host;
    for (const topic of TOPICS) {
      if (disk.savedList?.topics.includes(topic) !== inForce.topics.includes(topic))
        this.#fault(`rule 10: the saved list has other topics than the list in force ${when}`);
      if (this.#unproved.has(topic)) continue;
      if (follows.has(topic) && !inForce.topics.includes(topic))
        this.#fault(`rule 7: a topic of the host is gone without a word ${when}`);
      if (!follows.has(topic) && inForce.topics.includes(topic))
        this.#fault(`rule 10: a topic is followed without the host's knowledge ${when}`);
    }
    if (inForce.off.length > 0) this.#fault(`rule 10: the service still waits for "saved" ${when}`);
  }
}
