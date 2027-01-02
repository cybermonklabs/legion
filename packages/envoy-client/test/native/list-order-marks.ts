import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { NewsEntry } from "../../src/native/session-news";
import type { Debts } from "./list-order-debts";
import type { Fault, Outside } from "./list-order-facts";
import { isEndOfMark, type ListHost } from "./list-order-host";

export class MarkJudge {
  readonly #fault: Fault;
  readonly #host: ListHost;
  readonly #debts: Debts;
  hasGap = false;
  readonly #holding = new Map<number, string>();
  readonly #ofAnswers = new Set<number>();
  readonly #ofQuestions = new Set<number>();
  #isPast = false;
  #isMarkDue = false;
  #recoveries = 0;
  #isOpen = false;
  readonly #ends = new Map<number, number>();
  #gap?: { readonly gap: SessionMailPageGap; readonly sleeps: boolean };
  #owesKnewList = false;
  #knewList?: boolean;

  constructor(host: ListHost, debts: Debts, fault: Fault) {
    this.#host = host;
    this.#debts = debts;
    this.#fault = fault;
  }

  starts(): void {
    this.hasGap = false;
    this.#holding.clear();
    this.#ofAnswers.clear();
    this.#ofQuestions.clear();
    this.#isPast = false;
    this.#isMarkDue = false;
    this.#recoveries += 1;
    const { listWasAsked, savedList } = this.#host.disk;
    this.#isOpen = listWasAsked;
    this.#owesKnewList = savedList === undefined && !listWasAsked;
    this.#knewList = undefined;
    this.#ends.clear();
  }

  begins(): void {
    this.#gap = undefined;
  }

  hearsOfList(isKnown: boolean): void {
    if (this.#owesKnewList && (isKnown || !this.#debts.isOfNew)) this.#knewList = isKnown;
    this.#owesKnewList = false;
  }

  hasNoList(isNewRecovery: boolean): void {
    this.#isPast = false;
    if (!isNewRecovery) return;
    this.#isMarkDue = true;
    this.#recoveries += 1;
    this.#isOpen = !this.#debts.isOfNew;
  }

  takesIn(gap: SessionMailPageGap | undefined): void {
    this.#gap = gap === undefined ? undefined : { gap, sleeps: this.#isOpen };
  }

  get holding(): readonly string[] {
    return [...this.#holding.values()];
  }

  goesOut({ news }: NewsEntry): void {
    if (
      news.listAskIsOver &&
      (this.#debts.question?.waiting !== undefined || this.#ofQuestions.size > 0)
    )
      this.#fault("rule 9: the mark ends while a list waits for the host and its save");
    if (news.listAskIsOver && this.#debts.lost !== undefined)
      this.#fault("rule 9: an end of the mark goes out after a newer no_list");
  }

  saved(id: number): void {
    if (this.#ends.get(id) === this.#recoveries) this.#isOpen = false;
    this.#ends.delete(id);
    this.#holding.delete(id);
    this.#ofAnswers.delete(id);
    this.#ofQuestions.delete(id);
  }

  isPastGaps(canRead: boolean): boolean {
    if (!canRead || (this.#isPast && !this.#host.disk.listWasAsked)) return false;
    this.#isPast = true;
    return true;
  }

  hears(
    fresh: readonly NewsEntry[],
    how: {
      readonly own?: NewsEntry;
      readonly isRestored: boolean;
      readonly isAnswer: boolean;
      readonly isQuestion: boolean;
    }
  ): void {
    const { own, isRestored, isAnswer, isQuestion } = how;
    this.#hearsGap(fresh, own);
    for (const { id, news } of fresh) {
      if (isEndOfMark(news)) this.#ends.set(id, this.#recoveries);
      const isWord = news.listWasAsked || news.listAskIsOver || news.followsGone;
      if (isAnswer && !isWord) this.#ofAnswers.add(id);
    }
    const back = own ?? fresh.find(({ news }) => news.takenOn.length > 0);
    if (back !== undefined && isRestored) this.#holding.set(back.id, "a restored topic");
    if (own !== undefined && isQuestion) this.#ofQuestions.add(own.id);
  }

  #hearsGap(fresh: readonly NewsEntry[], own: NewsEntry | undefined): void {
    const { gap, sleeps = false } = this.#gap ?? {};
    if (fresh.some(({ news }) => news.gap !== undefined && news !== own?.news))
      this.#fault("rule 9: the gap of an answer is saved apart from its list");
    const told = own?.news.gap;
    if (told === undefined) {
      if (gap !== undefined) this.#fault("rule 9: the gap of an answer is not saved with its list");
      return;
    }
    if (gap === undefined) {
      this.#fault("rule 9: a gap is told that no answer has named");
      return;
    }
    const { followsSlept = false, ...rest } = told;
    if (JSON.stringify(rest) !== JSON.stringify(gap))
      this.#fault("rule 9: the gap of an answer reaches the host in other words");
    if (followsSlept !== sleeps)
      this.#fault('rule 9: "followsSlept" does not say whether a recovery is open');
  }

  hearsMarks(fresh: readonly NewsEntry[], saves: readonly NewsEntry[], isGone: boolean): void {
    const words = fresh.filter(({ news }) => news.knewList !== undefined);
    if (words.length > 1 || words[0]?.news.knewList !== this.#knewList)
      this.#fault('rule 7: "knewList" is not what the first answer to the list says');
    this.#knewList = undefined;
    for (const { id } of words) this.#holding.set(id, "knewList");
    for (const { id, news } of fresh) {
      if (news.listWasAsked) {
        this.#holding.set(id, "the mark");
        if (this.#debts.lost === undefined || !this.#isMarkDue)
          this.#fault("rule 9: the mark is written without no_list");
        this.#isMarkDue = false;
      }
      if (news.followsGone) this.#holding.set(id, "the empty list");
      if (news.listAskIsOver && (!this.#isPast || this.hasGap || this.#debts.lost !== undefined))
        this.#fault("rule 9: the mark is ended before a page is past the gaps");
      if (news.listAskIsOver && saves.some((entry) => entry.news.gap?.followsSlept))
        this.#fault("rule 9: the mark is ended apart from the save of an answer's gap");
    }
    if (fresh.some(({ news }) => news.followsGone) !== isGone)
      this.#fault("rule 7: the host is told at the wrong time that its follows are gone");
    for (const [id, what] of this.#holding)
      if (what === "the mark" && !saves.some((entry) => entry.id === id)) this.#holding.delete(id);
    const ends = saves.filter(({ news }) => isEndOfMark(news));
    if (this.lacksMark(saves) && !this.#isMarked(saves, "queued") && !this.#isEndOut)
      this.#fault("rule 9: the mark is not written after no_list");
    if (
      this.#host.disk.listWasAsked &&
      this.#isPast &&
      !this.hasGap &&
      this.#debts.lost === undefined &&
      this.#debts.question === undefined &&
      this.#ofQuestions.size === 0 &&
      ends.length === 0
    )
      this.#fault("rule 9: the end of the mark is not written");
  }

  get #isEndOut(): boolean {
    return this.#host.saving?.news.listAskIsOver === true;
  }

  #isMarked(saves: readonly NewsEntry[], where: "saved" | "queued"): boolean {
    let isMarked = this.#host.disk.listWasAsked;
    for (const { news } of saves) {
      if (isEndOfMark(news)) isMarked = false;
      if (news.listWasAsked && where === "queued") isMarked = true;
    }
    return isMarked;
  }

  lacksMark(saves: readonly NewsEntry[]): boolean {
    return (
      this.#debts.lost !== undefined && !this.#debts.isOfNew && !this.#isMarked(saves, "saved")
    );
  }

  asksHost({ isHostAsked, saves }: Outside): void {
    const question = this.#debts.question;
    if (question === undefined) {
      if (isHostAsked) this.#fault("rule 7: the host is asked, though nothing needs its list");
      return;
    }
    const tooEarly =
      (question.endOut !== undefined &&
        "rule 9: the host is asked before the save that ends the mark has its result") ||
      (question.waiting === undefined &&
        this.lacksMark(saves) &&
        "rule 9: the host is asked before the mark is saved");
    if (tooEarly !== false) {
      if (isHostAsked) this.#fault(tooEarly);
      return;
    }
    const mayWait = this.#ofAnswers.size > 0 || this.#holding.size > 0 || this.#isEndOut;
    if (!isHostAsked && !mayWait) this.#fault("rule 7: the host is not asked for its list");
  }
}
