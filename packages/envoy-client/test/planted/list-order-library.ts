import {
  change,
  type Follows,
  heartbeat,
  isHostAsked,
  type ListCall,
  type ListMoment,
  newFollows,
  reconnect,
  retryList,
  signIn,
  startList,
} from "../../src/native/follows";
import { takeAnswer, wholeList } from "../../src/native/list-answer";
import { askEndFailed, endAsk, pastGaps, saveNews } from "../../src/native/list-save";
import { isNext, newMailbox } from "../../src/native/mailbox";
import type { NewsEntry, TopicChange } from "../../src/native/session-news";
import type { Disk } from "./list-order-host";
import type { Answer, KnownMail } from "./list-order-service";

const AFTER_ANY_WAIT = 100_000_000;

/** The library as its callers use it: nothing else of a search looks into it. */
export class ListLibrary {
  #state: Follows;

  constructor(disk: Disk) {
    this.#state = newFollows(disk);
  }

  #seen = new Map<number, NewsEntry>();
  #list: any;
  #refused: any[] = [];
  #added: readonly string[] = [];
  #told = new Set<string>();
  get saves(): readonly NewsEntry[] {
    const plant = (globalThis as any).plant;
    return this.#state.news.map((entry) => {
      const known = this.#seen.get(entry.id);
      if (known !== undefined) return known;
      const waiting = [...this.#state.news].filter(({ id }) => id < entry.id).map(({ id }) => this.#seen.get(id)!);
      const off = new Set(waiting.flatMap(({ news }) => news.takenOff.filter(({ reason }) => reason !== "changed_elsewhere").map(({ topic }) => topic)));
      let news: any = entry.news;
      const byService = news.takenOff.filter((one: any) => one.reason !== "changed_elsewhere");
      if (plant === "newer list with t is silent" && news.list) news = { ...news, takenOn: news.takenOn.filter((one: any) => !this.#told.has(one.topic)) };
      if (plant === "older list is saved with t" && news.list && this.#list) news = { ...news, list: { ...news.list, topics: this.#list.topics, leavesOut: this.#list.leaves_out } };
      if (plant === "t is gone elsewhere while the notice waits" && news.list) { const more = [...off].filter((topic) => !news.list.topics.includes(topic) && !news.takenOff.some((one: any) => one.topic === topic)); news = { ...news, takenOff: [...news.takenOff, ...more.map((topic) => ({ topic, reason: "changed_elsewhere" }))] }; }
      if (plant === "second loss elsewhere is silent" && waiting.some(({ news }) => news.takenOff.length > 0)) news = { ...news, takenOff: news.takenOff.filter((one: any) => one.reason !== "changed_elsewhere") };
      if (plant === "second removal is silent" && byService.some((one: any) => this.#told.has(one.topic))) news = { ...news, takenOff: news.takenOff.filter((one: any) => !this.#told.has(one.topic)) };
      if (plant === "ended follows are not named" && byService.length > 0) news = { ...news, answered: [] };
      if (plant === "answered wishes are not named" && news.list) news = { ...news, answered: news.answered.slice(1) };
      if (plant === "removal comes as restored too" && byService.length > 0 && news.list) news = { ...news, takenOn: [...news.takenOn, { topic: byService[0].topic, reason: "changed_elsewhere" }] };
      const isSame = (one: any) => (other: any) => one.topic === other.topic && one.reason === other.reason;
      const refusedBefore = waiting.flatMap(({ news }) => news.refused);
      if (plant === "refusal of a wish is left out while the same waits" && news.answered.length > 0) news = { ...news, refused: news.refused.filter((one: any) => !refusedBefore.some(isSame(one))) };
      if (plant === "the same waiting refusal is told twice" && news.list) news = { ...news, refused: [...news.refused, ...this.#refused.filter((one: any) => refusedBefore.some(isSame(one)) && !news.refused.some(isSame(one)))] };
      if (plant === "a followed topic is struck from its own answer's list" && news.list) news = { ...news, list: { ...news.list, topics: news.list.topics.filter((topic: string) => !(this.#told.has(topic) && this.#added.includes(topic))) } };
      if (plant === "restored topic is silent" && news.list) news = { ...news, takenOn: [] };
      for (const one of byService) this.#told.add(one.topic);
      const next = news === entry.news ? entry : { ...entry, news };
      this.#seen.set(entry.id, next);
      return next;
    });
  }
  get answers(): number {
    return this.#state.listAnswers;
  }
  get moment(): ListMoment {
    const { listAnswers, savedNews } = this.#state;
    if ((globalThis as any).plant === 'fence has no list answers') return { listAnswers: -1, savedNews };
    if ((globalThis as any).plant === 'fence has no saves') return { listAnswers, savedNews: 1e9 };
    return { listAnswers, savedNews };
  }
  get isHostAsked(): boolean {
    return isHostAsked(this.#state) || ((globalThis as any).plant === 'host is asked before the saves' && this.#state.news.length > 0 && (this.#state as any).newsCount % 3 === 0);
  }

  offers(isAgain: boolean): ListCall | undefined {
    return this.#next(isAgain)?.call;
  }

  sends(isAgain: boolean): ListCall | undefined {
    const next = this.#next(isAgain);
    this.#state = next?.state ?? this.#state;
    return next?.call;
  }

  #next(isAgain: boolean) {
    return startList(isAgain ? retryList(this.#state) : this.#state, AFTER_ANY_WAIT);
  }

  answer(call: ListCall, answer: Answer, saving: number | undefined): void {
    this.#added = call.add;
    if (typeof answer !== 'string' && 'list' in answer) { this.#list = answer.list; this.#refused = answer.status === 'stored' ? [...answer.refused] : []; }
    this.#state = takeAnswer(this.#state, call, answer, 0, () => 0, (globalThis as any).plant === 'mark end on its way is unknown' ? undefined : saving);
  }
  whole(words: readonly TopicChange[] | "not-known"): void {
    this.#state = wholeList(this.#state, words);
  }
  change(words: readonly TopicChange[]): void {
    this.#state = change(this.#state, words);
  }
  saved(id: number): void {
    this.#state = saveNews(this.#state, id);
  }
  saveFailed(id: number): void {
    if ((globalThis as any).plant !== 'failed end of the mark is not told') this.#state = askEndFailed(this.#state, id);
  }
  signIn(why: "rights" | "log"): void {
    if ((globalThis as any).plant !== 'rights start no list' || why !== 'rights') this.#state = signIn(this.#state, why);
  }
  reconnect(): void {
    this.#state = reconnect(this.#state);
  }
  heartbeat(sent: ListMoment, mail: KnownMail): void {
    const word = (globalThis as any).plant === 'heartbeat number is dropped' ? { ...mail, list_seq: (this.#state as any).list?.list_seq ?? mail.list_seq } : mail;
    this.#state = heartbeat(this.#state, (globalThis as any).plant === 'old heartbeat counts' ? this.moment : (globalThis as any).plant === 'heartbeat before the save counts' ? { ...sent, savedNews: this.moment.savedNews } : sent, word);
  }
  pastGaps(): void {
    this.#state = pastGaps(this.#state);
  }
  gapsAreSaved(): void {
    this.#state = endAsk(this.#state);
  }

  givesLive(log: string, list: bigint): boolean {
    const next = isNext(
      { ...newMailbox("s"), store: "m1", reading: "stands" },
      {
        mailbox_id: "m1",
        copy: {
          seq: 1n,
          log_seq: 1n,
          log_id: log,
          session: "s",
          message_id: "x",
          before: 0n,
          list_seq: list,
          kind: "message",
          first_at: 0,
          publication_digest: "",
          publisher: "",
          mention_dedupe_keys: new Map(),
          origin_subject: "",
          origin_project: "",
          body: "",
        },
      },
      {
        firstList: this.#state.firstList,
        isOwn: true,
        isFree: true,
        isKnown: false,
        hasWaiting: false,
      }
    );
    return next.kind === "give";
  }
}
