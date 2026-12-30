import {
  change,
  saveNews,
  type Follows,
  heartbeat,
  type ListCall,
  newFollows,
  reconnect,
  retryList,
  signIn,
  startList,
} from "../../src/native-first/follows";
import { takeAnswer, wholeList } from "../../src/native-first/list-answer";
import { isNext, newMailbox } from "../../src/native-first/mailbox";
import type { NewsEntry, TopicChange } from "../../src/native-first/session-news";
import type { Disk } from "./list-order-host";
import type { Answer, KnownMail } from "./list-order-service";

const AFTER_ANY_WAIT = 100_000_000;

/** The library as its callers use it: nothing else of a search looks into it. */
export class ListLibrary {
  #state: Follows;

  constructor(disk: Disk) {
    this.#state = newFollows(disk);
  }

  get saves(): readonly NewsEntry[] {
    return this.#state.news;
  }
  get answers(): number {
    return this.#state.listAnswers;
  }
  get moment(): number {
    return this.#state.listAnswers;
  }
  get isHostAsked(): boolean {
    return (this.#state as any).whole === "wanted";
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
    return startList(isAgain || (this.#state as any).open !== undefined ? retryList(this.#state) : this.#state, AFTER_ANY_WAIT);
  }

  answer(call: ListCall, answer: Answer, saving: number | undefined): void {
    this.#state = takeAnswer(this.#state, call, answer, 0, () => 0, saving);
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
    this.#state = this.#state;
  }
  signIn(why: "rights" | "log"): void {
    this.#state = signIn(this.#state, why);
  }
  reconnect(): void {
    this.#state = reconnect(this.#state);
  }
  heartbeat(sent: any, mail: KnownMail): void {
    this.#state = heartbeat(this.#state, sent, mail);
  }
  pastGaps(): void {
    this.#state = this.#state;
  }
  gapsAreSaved(): void {
    this.#state = this.#state;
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
