import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry, TopicChange } from "../../src/native/session-news";
import { type ListHost, takenOffByService } from "./list-order-host";
import type { Answer, KnownMail } from "./list-order-service";
import { type Owed, type Sent, type Taking, TopicJudge } from "./list-order-topics";

/** What the judge sees of the library from outside after each event. */
export interface Outside {
  readonly saves: readonly NewsEntry[];
  readonly isHostAsked: boolean;
  readonly next?: ListCall;
  /** The newest try that is still out. */
  readonly last?: ListCall;
  readonly isOut: boolean;
  readonly givesLive: (log: string, list: bigint) => boolean;
}

interface LostList {
  readonly base: ListCall["base"];
  topics: readonly string[];
}

interface Question {
  readonly waiting?: Taking & { readonly list: SessionList };
  endOut?: number;
}

/** The debts of the list by rules 6, 7, 9 and 13: each has one beginning and one end, and no other event ends it. */
export class ListJudge {
  readonly faults: string[] = [];
  readonly topics: TopicJudge;
  readonly #host: ListHost;
  hasGap = false;

  #answers = 0;
  #seen = 0;
  #start: Owed = "yes";
  #rights = false;
  #query: Owed = "no";
  #heardNumber?: { readonly log: string; readonly seq: bigint | null; readonly base: bigint };
  #nullBase: Owed = "no";
  #doubtful = 0;
  #lost?: LostList;
  #question?: Question;
  readonly #holding = new Map<number, string>();
  readonly #ofAnswers = new Set<number>();
  readonly #ofQuestions = new Set<number>();
  #isAnswer = false;
  #isQuestion = false;
  #first?: { readonly log: string; readonly seq: bigint };
  #isStored = false;
  #beganNew = false;
  #isPast = false;
  #isGone = false;
  #changedLog = false;
  #given: ReadonlySet<string> = new Set();

  constructor(host: ListHost) {
    this.#host = host;
    this.topics = new TopicJudge(host, (what) => this.#fault(what));
  }

  get answers(): number {
    return this.#answers;
  }
  get given(): ReadonlySet<string> {
    return this.#given;
  }

  /** A page is read only once the sign-in is stored. */
  get canRead(): boolean {
    return (
      this.#start === "no" && !this.#rights && this.#lost === undefined && this.#first !== undefined
    );
  }

  isSure({ at }: Sent): boolean {
    return at > this.#doubtful;
  }

  begins(now: number): void {
    this.topics.begins(now);
    this.#isGone = false;
    this.#isAnswer = false;
    this.#isQuestion = false;
  }

  starts(): void {
    this.topics.starts();
    this.hasGap = false;
    this.#seen = 0;
    this.#start = "yes";
    this.#rights = false;
    this.#query = "no";
    this.#heardNumber = undefined;
    this.#nullBase = "no";
    this.#lost = undefined;
    this.#question = undefined;
    this.#holding.clear();
    this.#ofAnswers.clear();
    this.#ofQuestions.clear();
    this.#first = undefined;
    this.#isStored = false;
    this.#beganNew = this.#host.disk.isNew;
    this.#isPast = false;
    this.#changedLog = false;
    this.#given = new Set();
  }

  changesRights(): void {
    this.#rights = true;
    this.#first = undefined;
  }

  answered(sent: Sent, answer: Answer): void {
    this.#answers += 1;
    if (answer === "list_too_large") this.#isTooLarge(sent);
    else if (answer.status === "no_list") this.#hasNoList(sent.call);
    else if (answer.status !== "ended") this.#hearsList(sent, answer);
  }

  #isTooLarge(sent: Sent): void {
    const { add, remove } = sent.call;
    this.#isAnswer = true;
    if (this.#query === "yes") this.#query = "may";
    const [topic] = add;
    if (topic !== undefined && add.length === 1 && remove.length === 0)
      this.topics.refuses(topic, sent);
  }

  #hasNoList({ base, whole }: ListCall): void {
    this.#hasReached();
    this.#start = "yes";
    this.#isPast = false;
    if (whole && this.#lost !== undefined) return;
    this.#lost = { base, topics: base === null ? [] : (this.topics.known?.topics ?? []) };
    this.#question = base === null ? {} : undefined;
  }

  #hearsList(
    sent: Sent,
    answer: Extract<SessionListResult, { readonly status: "stored" | "changed" }>
  ): void {
    const { base, start, whole } = sent.call;
    const { list } = answer;
    const heard = this.#heardNumber;
    const isReached =
      heard !== undefined &&
      heard.log === list.log_id &&
      heard.seq !== null &&
      (heard.seq < heard.base ? list.list_seq === heard.seq : list.list_seq >= heard.seq);
    if (heard === undefined || isReached) this.#hasReached();
    else if (answer.status === "changed" || heard.seq === null) this.#query = "may";
    if (answer.status === "stored") {
      if (start) this.#start = this.isSure(sent) ? "no" : "may";
      this.#rights = false;
      this.#isStored = true;
      this.#takesIn(list, { sent, stored: answer });
      return;
    }
    const isOther = base === null || base.log_id !== list.log_id;
    const isLower = !isOther && list.list_seq < base.list_seq;
    const isByMark = isOther && !whole && start && this.#host.disk.listWasAsked;
    const isAddBack = isLower || (isOther && whole) || isByMark;
    if (!isAddBack || (whole && base === null)) {
      this.#takesIn(list, { sent, isAddBack });
      return;
    }
    const saving = this.#host.saving;
    this.#question = {
      waiting: { list, sent, isAddBack },
      ...(isByMark && saving?.news.listAskIsOver ? { endOut: saving.id } : {}),
    };
  }

  #hasReached(): void {
    this.#query = "no";
    this.#heardNumber = undefined;
  }

  #takesIn(list: SessionList, how: Taking): void {
    const isOtherLog = this.topics.known !== undefined && this.topics.known.log !== list.log_id;
    const place = { log: list.log_id, seq: list.list_seq };
    this.#isAnswer = true;
    this.#isQuestion = how.isAddBack === true;
    this.topics.takesIn(list, how);
    if (how.stored !== undefined) {
      this.#changedLog = false;
      if (this.#first?.log !== place.log || place.seq < this.#first.seq) this.#first = place;
    } else if (isOtherLog) {
      this.#changedLog = true;
      this.#start = "yes";
    }
    if (this.#heardNumber?.log === place.log && this.#heardNumber.seq === place.seq)
      this.#hasReached();
    this.#lost = undefined;
    this.#nullBase = "no";
  }

  /** The host has answered the question for its whole list. */
  gives(words: readonly TopicChange[] | "not-known"): void {
    const question = this.#question;
    this.#question = undefined;
    if (words !== "not-known") {
      this.topics.gives(words);
      this.#given = new Set(words.map(({ id }) => id));
    }
    const isUnknown = words === "not-known";
    if (question?.waiting !== undefined)
      this.#takesIn(question.waiting.list, { ...question.waiting, isUnknown });
    else if (this.#lost !== undefined) {
      this.#lost.topics = isUnknown ? [] : words.map(({ topic }) => topic);
      this.#isGone = isUnknown;
      if (isUnknown) this.topics.forgetsAll();
    }
  }

  goesOut({ news }: NewsEntry): void {
    if (news.listAskIsOver && (this.#question?.waiting !== undefined || this.#ofQuestions.size > 0))
      this.#fault("rule 9: the mark ends while a list waits for the host and its save");
  }

  saved(entry: NewsEntry, now: number): void {
    this.topics.saved(entry, now);
    this.#holding.delete(entry.id);
    this.#ofAnswers.delete(entry.id);
    this.#ofQuestions.delete(entry.id);
    const off = takenOffByService(entry.news);
    const lost = this.#lost;
    if (lost !== undefined) {
      const given = lost.base === null ? this.#given : new Set<string>();
      lost.topics = lost.topics.filter(
        (topic) => !(off.includes(topic) && this.topics.isGone(topic, given))
      );
    }
    const question = this.#question;
    if (question?.waiting === undefined || question.endOut !== entry.id) return;
    this.#question = undefined;
    this.#takesIn(question.waiting.list, { sent: question.waiting.sent });
  }

  saveFailed({ id }: NewsEntry): void {
    if (this.#question?.endOut === id) this.#question.endOut = undefined;
  }

  isPastGaps(): boolean {
    if (!this.canRead || (this.#isPast && !this.#host.disk.listWasAsked)) return false;
    this.#isPast = true;
    return true;
  }

  /** What a heartbeat's answer says counts only if it went out after the latest list answer. */
  beats(
    mail: KnownMail,
    sent: { readonly at: number; readonly answers: number },
    call: { readonly since: number; readonly adds: ReadonlySet<string> } | undefined,
    now: number
  ): void {
    if (sent.answers !== this.#answers) return;
    const { since = Infinity, adds = new Set<string>() } = call ?? {};
    this.topics.beats(mail, sent.at, { topics: adds, isAbandoned: since <= this.#doubtful });
    if (this.#lost !== undefined) return;
    const known = this.topics.known;
    const isOther = known !== undefined && mail.log_id !== known.log;
    if (isOther) this.#isInOtherLog(now);
    if (mail.replaces_wanted) this.#owesStart(now);
    if (!isOther && known !== undefined && mail.list_seq !== known.seq) {
      this.#query = this.#question === undefined ? "yes" : "may";
      this.#heardNumber = { log: mail.log_id, seq: mail.list_seq, base: known.seq };
    }
  }

  hearsOtherLog(log: string, now: number): boolean {
    const known = this.topics.known;
    if (
      known === undefined ||
      known.log === log ||
      this.#lost !== undefined ||
      this.#start === "yes" ||
      this.#rights
    )
      return false;
    this.#isInOtherLog(now);
    return true;
  }

  #isInOtherLog(now: number): void {
    const isSure = this.#start !== "yes" && this.#question === undefined;
    if (this.#nullBase !== "yes") this.#nullBase = isSure ? "yes" : "may";
    this.#owesStart(now);
  }

  #owesStart(now: number): void {
    if (this.#start !== "yes") this.#start = this.#question === undefined ? "yes" : "may";
    this.#doubtful = now;
  }

  sees(outside: Outside): void {
    this.#hears(outside.saves);
    this.#asksHost(outside);
    this.#goes(outside);
    this.#givesLive(outside);
  }

  rests(saves: readonly NewsEntry[], when: string): void {
    const { changes, listWasAsked } = this.#host.disk;
    const owed = this.#owed();
    if (owed !== undefined) this.#fault(`${owed} ${when}`);
    if (this.#question !== undefined) this.#fault(`rule 7: the host's list stays asked ${when}`);
    if (changes.length > 0) this.#fault(`rule 7: a wish has no saved answer in the end ${when}`);
    if (saves.length > 0) this.#fault(`rule 10: a save stays behind ${when}`);
    if (listWasAsked) this.#fault(`rule 9: the mark never ends ${when}`);
  }

  neverRests(): void {
    this.#fault("rule 7: the list never comes to rest");
  }

  agrees(
    log: string,
    list:
      | {
          readonly seq: bigint;
          readonly topics: readonly string[];
          readonly off: readonly string[];
        }
      | undefined,
    when: string
  ): void {
    const { at } = this.#host.disk.savedList ?? {};
    if (at?.logId !== log || at.listSeq !== list?.seq)
      this.#fault(`rule 13: the host's saved list is not the one in force ${when}`);
    this.topics.agrees(list ?? { topics: [], off: [] }, when);
  }

  #fault(what: string): void {
    if (!this.faults.includes(what)) this.faults.push(what);
  }

  #hears(saves: readonly NewsEntry[]): void {
    const fresh = saves.filter(({ id }) => id > this.#seen);
    const { own, isRestored } = this.topics.hears(fresh);
    for (const { id, news } of fresh) {
      const isWord = news.listWasAsked || news.listAskIsOver || news.followsGone;
      if (this.#isAnswer && !isWord) this.#ofAnswers.add(id);
    }
    if (own !== undefined && isRestored) this.#holding.set(own.id, "a restored topic");
    if (own !== undefined && this.#isQuestion) this.#ofQuestions.add(own.id);
    this.#hearsMarks(fresh, saves);
    this.#seen = Math.max(this.#seen, ...fresh.map(({ id }) => id));
  }

  #hearsMarks(fresh: readonly NewsEntry[], saves: readonly NewsEntry[]): void {
    for (const { id, news } of fresh) {
      if (news.listWasAsked) {
        this.#holding.set(id, "the mark");
        if (this.#lost === undefined) this.#fault("rule 9: the mark is written without no_list");
      }
      if (news.followsGone) this.#holding.set(id, "the empty list");
      if (news.listAskIsOver && (!this.#isPast || this.hasGap || this.#lost !== undefined))
        this.#fault("rule 9: the mark is ended before a page is past the gaps");
    }
    if (fresh.some(({ news }) => news.followsGone) !== this.#isGone)
      this.#fault("rule 7: the host is told at the wrong time that its follows are gone");
    for (const [id, what] of this.#holding)
      if (what === "the mark" && !saves.some((entry) => entry.id === id)) this.#holding.delete(id);
    const ends = saves.filter(({ news }) => news.listAskIsOver);
    if (this.#lacksMark(saves) && !this.#isMarked(saves, "queued") && !this.#isEndOut)
      this.#fault("rule 9: the mark is not written after no_list");
    if (
      this.#host.disk.listWasAsked &&
      this.#isPast &&
      !this.hasGap &&
      this.#lost === undefined &&
      this.#question === undefined &&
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
      if (news.listAskIsOver) isMarked = false;
      if (news.listWasAsked && where === "queued") isMarked = true;
    }
    return isMarked;
  }

  #lacksMark(saves: readonly NewsEntry[]): boolean {
    const isOfNew = this.#beganNew && !this.#isStored;
    return this.#lost !== undefined && !isOfNew && !this.#isMarked(saves, "saved");
  }

  #asksHost({ isHostAsked, saves }: Outside): void {
    const question = this.#question;
    if (question === undefined) {
      if (isHostAsked) this.#fault("rule 7: the host is asked, though nothing needs its list");
      return;
    }
    const tooEarly =
      (question.endOut !== undefined &&
        "rule 9: the host is asked before the save that ends the mark has its result") ||
      (question.waiting === undefined &&
        this.#lacksMark(saves) &&
        "rule 9: the host is asked before the mark is saved") ||
      (this.#ofAnswers.size > 0 &&
        "rule 7: the host is asked before it has saved the answers of earlier lists");
    if (tooEarly !== false) {
      if (isHostAsked) this.#fault(tooEarly);
    } else if (!isHostAsked && this.#holding.size === 0 && !this.#isEndOut)
      this.#fault("rule 7: the host is not asked for its list");
  }

  #owed(): string | undefined {
    if (this.#lost !== undefined) return "rule 7: the whole list does not go after no_list";
    if (this.#start === "yes") return "rule 7: an owed sign-in does not go";
    if (this.#rights) return "rule 6: no list goes under the new rights";
    if (this.topics.isWishOwed) return "rule 7: a wish of the host does not go";
    if (this.topics.isWordOwed) return 'rule 10: the word "saved" does not go';
    if (this.#query === "yes") return "rule 13: another number in a heartbeat starts no list";
    return undefined;
  }

  #goes({ next, last, isOut, saves }: Outside): void {
    const isAsking = this.#question !== undefined;
    if (next === undefined) {
      if (isAsking || this.#holding.size > 0 || this.#lacksMark(saves)) return;
      const owed = this.#owed();
      if (owed !== undefined) this.#fault(owed);
      if (this.#start === "may") this.#start = "no";
      if (this.#query === "may") this.#query = "no";
      if (this.#nullBase === "may") this.#nullBase = "no";
      this.topics.dropsDoubtfulWords();
      return;
    }
    for (const what of this.#holding.values())
      this.#fault(`rule 7: a list goes before the save of ${what}`);
    if (isAsking) this.#fault("rule 7: a list goes before the host has given its own");
    if (this.#lacksMark(saves)) this.#fault("rule 9: a list goes before the mark is saved");
    if (next.new_session !== (this.#beganNew && !this.#isStored))
      this.#fault("rule 7: new_session is not said until the first stored alone");
    if (this.#lost !== undefined) this.#goesWhole(next, this.#lost);
    else this.#goesInPart(next, last, isOut);
  }

  #goesWhole(call: ListCall, { base, topics }: LostList): void {
    if (!call.whole) {
      this.#fault("rule 7: after no_list something else goes than the list");
      return;
    }
    if (!call.start) this.#fault("rule 13: a whole list goes without start");
    if (call.base?.log_id !== base?.log_id || call.base?.list_seq !== base?.list_seq)
      this.#fault("rule 7: a whole list goes on another base");
    const wish = (topic: string) => (base === null ? this.topics.newest(topic)?.kind : undefined);
    const isOpen = (topic: string): boolean => this.topics.isRemovalUnsaved(topic);
    const isLeftOut = (topic: string): boolean => wish(topic) === "unfollow" || isOpen(topic);
    if (topics.some((topic) => !call.add.includes(topic) && !isLeftOut(topic)))
      this.#fault("rule 7: a whole list lacks a topic");
    const isIn = (topic: string): boolean => topics.includes(topic) || isOpen(topic);
    if (call.add.some((topic) => !isIn(topic) && wish(topic) !== "follow"))
      this.#fault("rule 7: a whole list has a topic too many");
  }

  #goesInPart(call: ListCall, last: ListCall | undefined, isOut: boolean): void {
    if (call.whole) {
      this.#fault("rule 7: a whole list goes without no_list");
      return;
    }
    const { add, remove, saved, base } = call;
    const hasChange = add.length + remove.length > 0;
    const known = this.topics.known;
    if (this.#rights && hasChange)
      this.#fault("rule 6: a change goes before the list under the new rights");
    if ((this.#start === "yes" || call.start) && hasChange)
      this.#fault("rule 7: a change goes before the sign-in");
    if (this.#start === "yes" && !call.start) this.#fault("rule 7: a sign-in goes without start");
    if (this.#start === "no" && call.start) this.#fault("rule 7: a start goes that nobody owes");
    if (add.some((topic) => this.topics.isRemovalUnsaved(topic)))
      this.#fault("rule 10: a follow goes before the save that tells of its removal");
    else if (
      add.some(
        (topic) => this.topics.newest(topic)?.kind !== "follow" && !last?.add.includes(topic)
      )
    )
      this.#fault("rule 7: a topic is added that the host does not wish now");
    if (
      remove.some(
        (topic) => this.topics.newest(topic)?.kind !== "unfollow" && !last?.remove.includes(topic)
      )
    )
      this.#fault("rule 7: a topic is ended that the host does not end now");
    if (saved.some((topic) => !this.topics.hasWord(topic)))
      this.#fault('rule 10: "saved" names a topic that the host has not saved');
    const isKnown = base !== null && base.log_id === known?.log && base.list_seq === known.seq;
    const isNull = base === null && (known === undefined || this.#nullBase !== "no");
    if (this.#nullBase === "yes" ? !isNull : !isKnown && !isNull)
      this.#fault("rule 7: a list goes on another base than the last list taken in");
    const isOwed = this.#owed() !== undefined || this.#start === "may" || this.#query === "may";
    if (!isOwed && !this.topics.hasWord() && !isOut)
      this.#fault("rule 7: a list goes that nobody owes");
  }

  #givesLive({ givesLive }: Outside): void {
    const known = this.topics.known;
    if (!this.canRead || this.#changedLog || this.#first === undefined || known === undefined)
      return;
    const { log, seq } = this.#first;
    if (!givesLive(log, known.log === log && known.seq > seq ? known.seq : seq))
      this.#fault("rule 13: a live copy of the present list is not given");
    if (givesLive(log, seq - 1n))
      this.#fault("rule 13: a live copy from before the first list is given");
  }
}
