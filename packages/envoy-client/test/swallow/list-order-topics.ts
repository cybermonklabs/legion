import type { SessionList } from "@legion/contracts/envoy-native";
import type { NewsEntry, TopicChange } from "../../src/native-swallow/session-news";
import { type Fault, nothingDue, type Place, type Taking } from "./list-order-facts";
import { type ListHost, takenOffByService } from "./list-order-host";
import { RemovalJudge } from "./list-order-removals";
import { SavedListJudge } from "./list-order-saved";
import { CLOSED, TOPICS } from "./list-order-service";
import { WishJudge } from "./list-order-wishes";

/** Rule 10 and the wishes of rule 7: what the host has to hear of each topic, and when a waiting change ends. */
export class TopicJudge {
  readonly wishes: WishJudge;
  readonly removals: RemovalJudge;
  readonly #fault: Fault;
  readonly #host: ListHost;
  readonly #saved: SavedListJudge;
  #due = nothingDue();

  constructor(host: ListHost, fault: Fault) {
    this.#host = host;
    this.#fault = fault;
    this.wishes = new WishJudge(fault);
    this.removals = new RemovalJudge(this.wishes);
    this.#saved = new SavedListJudge(host, this.wishes, this.removals, fault);
    this.starts();
  }

  begins(now: number): void {
    this.#due = nothingDue();
    this.wishes.begins(this.#due);
    this.removals.begins(this.#due, now);
    this.#saved.begins(this.#due);
  }

  /** A program knows only what stands on the disk, and not which removal was told. */
  starts(): void {
    this.wishes.starts(this.#host.disk.changes);
    this.removals.starts();
    this.#saved.starts();
  }

  get known(): (Place & { readonly topics: readonly string[] }) | undefined {
    return this.#saved.known;
  }

  get isTelling(): boolean {
    return this.removals.isTelling || this.wishes.isRemovalWaiting;
  }

  wants(word: TopicChange): void {
    this.wishes.wants(word);
    this.#saved.proves(word.topic);
  }

  forgetsAll(): void {
    this.#saved.forgetsAll();
  }

  takesIn(list: SessionList, how: Taking): void {
    const { sent, stored, isAddBack = false, isUnknown = false } = how;
    const place = { log: list.log_id, seq: list.list_seq };
    const named = new Set(list.taken_off.get(CLOSED));
    const explained = new Set(named);
    this.#due.list = list;
    if (stored !== undefined) {
      this.wishes.settles(sent, stored, explained);
      this.removals.confirms(sent);
    }
    for (const topic of TOPICS) {
      const holds = list.topics.includes(topic);
      const isNamed = named.has(topic);
      const isTold = this.removals.isTold(topic);
      const isAdded = stored !== undefined && sent.call.add.includes(topic);
      const over = isNamed ? "no" : this.removals.overBy(topic, { holds, isAdded, place, sent });
      if (isAddBack && !holds && !explained.has(topic)) this.#saved.comesBack(topic, isUnknown);
      this.#saved.compares(topic, {
        holds,
        isExplained: explained.has(topic),
        isTold,
        isNews: over === "no" && isTold ? "no" : over === "may" ? "may" : "yes",
      });
      this.removals.takesIn(topic, over, { holds, isNamed, place });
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
      this.#saved.comparesList(own.news.list, due.list, on);
    this.#saved.comparesTopics(on, words);
    this.wishes.compares(all);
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
    for (const topic of answered) this.#saved.proves(topic);
    for (const { topic } of [...news.takenOff, ...news.refused, ...news.takenOn])
      this.#saved.proves(topic);
  }

  agrees(
    inForce: { readonly topics: readonly string[]; readonly off: readonly string[] },
    when: string
  ): void {
    this.#saved.agrees(inForce, when);
  }
}
