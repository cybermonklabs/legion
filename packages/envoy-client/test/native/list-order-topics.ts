import type { SessionList } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry, TopicChange } from "../../src/native/session-news";
import {
  type Fault,
  type Held,
  heldAs,
  isSameHeld,
  nothingDue,
  type Outside,
  type Taking,
} from "./list-order-facts";
import { type ListHost, takenOffByService } from "./list-order-host";
import { RemovalJudge } from "./list-order-removals";
import { SavedListJudge } from "./list-order-saved";
import { CLOSED, TOPICS } from "./list-order-service";
import { isMarkedFollow, WishJudge } from "./list-order-wishes";

export class TopicJudge {
  readonly wishes: WishJudge;
  readonly removals: RemovalJudge;
  readonly #fault: Fault;
  readonly #host: ListHost;
  readonly #saved: SavedListJudge;
  #due = nothingDue();
  #isSameList = false;

  constructor(host: ListHost, fault: Fault) {
    this.#host = host;
    this.#fault = fault;
    this.wishes = new WishJudge(fault);
    this.removals = new RemovalJudge(this.wishes);
    this.#saved = new SavedListJudge(host, this.wishes, this.removals, fault);
    this.starts();
  }

  begins(now: number, clock: number): void {
    this.#due = nothingDue();
    this.wishes.begins(this.#due, clock);
    this.removals.begins(this.#due, now);
    this.#saved.begins(this.#due);
  }

  starts(): void {
    this.wishes.starts(this.#host.disk.changes);
    this.removals.starts();
    this.#saved.starts();
  }

  get known(): (Held & { readonly topics: readonly string[] }) | undefined {
    return this.#saved.known;
  }

  get isTelling(): boolean {
    return this.removals.isTelling || this.wishes.isRemovalWaiting;
  }

  wants(word: TopicChange): void {
    this.wishes.wants(word);
    if (!isMarkedFollow(word) || !this.wishes.isRemovalUnsaved(word.topic))
      this.#saved.proves(word.topic);
  }

  tries(call: ListCall): void {
    this.#saved.tries(call);
  }

  isAnswered(call: ListCall): void {
    this.#saved.isAnswered(call);
  }

  forgetsAll(stay: bigint | undefined): void {
    this.#saved.forgetsAll(stay);
  }

  takesIn(list: SessionList, how: Taking): void {
    const { sent, stored, isAddBack = false, isUnknown = false } = how;
    const place = heldAs(list);
    const named = new Set(list.taken_off.get(CLOSED));
    const explained = new Set(named);
    this.#due.list = list;
    this.#isSameList = isSameHeld(this.#saved.known, place);
    this.#saved.comparesWith(place.cameBy);
    if (stored !== undefined) {
      this.wishes.settles(sent, stored, explained, (topic) => this.#saved.has(topic));
      for (const topic of stored.added) explained.add(topic);
      this.removals.confirms(sent);
    }
    this.wishes.isOnList([
      ...list.topics,
      ...(stored?.added ?? []),
      ...(stored?.later?.topics ?? []),
    ]);
    const added = new Set(stored?.added);
    for (const topic of TOPICS) {
      const holds = list.topics.includes(topic);
      const isNamed = named.has(topic);
      const isTold = this.removals.isTold(topic);
      const isAdded = stored !== undefined && sent.call.add.includes(topic);
      const over = isAdded
        ? "yes"
        : isNamed
          ? "no"
          : this.removals.overBy(topic, { holds, isAdded, place, sent });
      if (isAddBack && !holds && !explained.has(topic)) this.#saved.comesBack(topic, isUnknown);
      this.#saved.compares(topic, {
        holds,
        isExplained: explained.has(topic),
        isAnswered: isAdded || (stored !== undefined && sent.call.remove.includes(topic)),
        isTold,
        isNews: over === "no" && isTold ? "no" : over === "may" ? "may" : "yes",
      });
      if (added.has(topic) && !this.#saved.has(topic) && (over !== "no" || !isTold))
        (over === "may" && isTold ? this.#due.mayMove : this.#due.moved).add(topic);
      else if (added.has(topic) && this.#saved.isSilent(topic)) this.#due.mayMove.add(topic);
      this.removals.takesIn(topic, over, { holds, isNamed, place, sent });
      if (added.has(topic) && !this.removals.isTold(topic)) this.removals.isAdded(topic);
    }
    this.#saved.adopts(list);
  }

  hears(fresh: readonly NewsEntry[]): {
    readonly own?: NewsEntry;
    readonly isRestored: boolean;
  } {
    const due = this.#due;
    const own = fresh.find(({ news }) => news.list !== undefined);
    const at = own?.news.list?.at;
    if (due.list !== undefined && own === undefined && !this.#isSameList)
      this.#fault("rule 7: a list that was taken in is not given to the host");
    if (due.list === undefined && own !== undefined)
      this.#fault("rule 7: a list is taken in, though it does not count now");
    if (at !== undefined && due.list !== undefined)
      if (!isSameHeld({ log: at.logId, seq: at.listSeq, write: at.write }, heldAs(due.list)))
        this.#fault("rule 7: a list is saved under another number or write than its own");
      else if (at.cameBy !== due.list.came_by)
        this.#fault("rule 7: a list is saved under another stay than its own");
    const all = fresh.map(({ news }) => news);
    if (
      own !== undefined &&
      all.some((news) => news !== own.news && (news.takenOn.length > 0 || news.takenOff.length > 0))
    )
      this.#fault("rule 10: a topic notice stands in another save than the adopted list");
    const on = all.flatMap(({ takenOn }) => takenOn.map(({ topic }) => topic));
    if (own?.news.list !== undefined && due.list !== undefined)
      this.#saved.comparesList(own.news.list, due.list, on, own.id);
    if (due.list !== undefined && own?.news.list !== undefined) {
      for (const item of own.news.list.leavesOut) {
        const wanted = due.list.leaves_out.find(({ topic }) => topic === item.topic);
        if (JSON.stringify(item.what) !== JSON.stringify(wanted?.what))
          this.#fault("rule 10: what a topic leaves out reaches the host in other words");
      }
    }
    if (
      all.some(({ takenOff }) =>
        takenOff.some(({ reason }) => reason !== "changed_elsewhere" && reason !== CLOSED)
      )
    )
      this.#fault("rule 10: a removal reaches the host with another reason than the service gave");
    this.#saved.comparesTopics(on, all);
    this.wishes.compares(all, own?.news);
    for (const entry of fresh) {
      const off = takenOffByService(entry.news);
      this.wishes.hears(entry, off);
      for (const topic of off) if (this.removals.tells(topic, entry.id)) this.#saved.loses(topic);
    }
    this.removals.tellsBack(on);
    const isRestored = this.#saved.restores(on);
    return { ...(own === undefined ? {} : { own }), isRestored };
  }

  saved(entry: NewsEntry, now: number): void {
    const { id, news } = entry;
    const off = takenOffByService(news);
    const back = news.takenOn.map(({ topic }) => topic);
    const answered = this.wishes.saved(entry, off, back);
    this.removals.saved(id, off, now);
    this.#saved.saved(back);
    for (const topic of answered) this.#saved.proves(topic, id);
    for (const { topic } of [...news.takenOff, ...news.refused, ...news.takenOn])
      this.#saved.proves(topic, id);
  }

  goes({ next, isOut }: Outside): void {
    if (next === undefined || next.whole) return;
    if (next.add.some((topic) => this.wishes.hasToWait(topic)))
      this.#fault("rule 11: a follow goes before the time that the service named for its topic");
    const named = [...next.saved, ...next.add, ...next.remove];
    if (!isOut && !next.start && this.removals.owedWords.some((topic) => !named.includes(topic)))
      this.#fault('rule 10: the next list after a save does not name its topic in "saved"');
  }

  agrees(
    inForce: { readonly topics: readonly string[]; readonly off: readonly string[] },
    when: string
  ): void {
    this.#saved.agrees(inForce, when);
  }
}
