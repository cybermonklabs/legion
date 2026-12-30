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

/** The library as its callers use it: nothing else of a search looks into it. */
export class ListLibrary {
  #state: Follows;
  #jitter = 0.999;

  constructor(disk: Disk) {
    this.#state = newFollows(disk);
  }

  get saves(): readonly NewsEntry[] {
    return this.#state.news;
  }
  get answers(): number {
    return this.#state.listAnswers;
  }
  get moment(): ListMoment {
    const { listAnswers, savedNews } = this.#state;
    return { listAnswers, savedNews };
  }
  get isHostAsked(): boolean {
    return isHostAsked(this.#state);
  }

  offers(isAgain: boolean, now: number): ListCall | undefined {
    return this.#next(isAgain, now)?.call;
  }

  sends(isAgain: boolean, now: number): ListCall | undefined {
    const next = this.#next(isAgain, now);
    this.#state = next?.state ?? this.#state;
    return next?.call;
  }

  #next(isAgain: boolean, now: number) {
    return startList(isAgain ? retryList(this.#state) : this.#state, now);
  }

  answer(call: ListCall, answer: Answer, saving: number | undefined, now: number): void {
    this.#jitter = 0.999 - this.#jitter;
    this.#state = takeAnswer(this.#state, call, answer, now, () => this.#jitter, saving);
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
    this.#state = askEndFailed(this.#state, id);
  }
  /** A live copy names this log. This library has no step for it, so only a sign-in that is owed begins. */
  hearsLog(_log: string, isOwed: boolean): boolean {
    if (isOwed) this.signIn("log");
    return isOwed;
  }
  signIn(why: "rights" | "log"): void {
    this.#state = signIn(this.#state, why);
  }
  reconnect(): void {
    this.#state = reconnect(this.#state);
  }
  heartbeat(sent: ListMoment, mail: KnownMail): void {
    this.#state = heartbeat(this.#state, sent, mail);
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
