import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry, TopicChange } from "../../src/native/session-news";
import { CallJudge, isFollowAlone } from "./list-order-call";
import { Debts } from "./list-order-debts";
import {
  type Held,
  heldAs,
  type OpenCall,
  type Outside,
  type Sent,
  type Taking,
} from "./list-order-facts";
import { isEndOfMark, type ListHost } from "./list-order-host";
import { MarkJudge } from "./list-order-marks";
import type { Answer, KnownMail } from "./list-order-service";
import { TopicJudge } from "./list-order-topics";

export class ListJudge {
  readonly faults: string[] = [];
  readonly topics: TopicJudge;
  readonly marks: MarkJudge;
  readonly #host: ListHost;
  readonly #debts = new Debts();
  readonly #calls: CallJudge;

  tooLongCalls = 0;
  #answers = 0;
  #seen = 0;
  #isAnswer = false;
  #isRunning = false;
  #startAt?: number;
  #isQuestion = false;
  #first?: Held;
  #isGone = false;
  #given: ReadonlySet<string> = new Set();
  #saves: readonly NewsEntry[] = [];

  constructor(host: ListHost) {
    const fault = (what: string): void => this.#fault(what);
    this.#host = host;
    this.topics = new TopicJudge(host, fault);
    this.marks = new MarkJudge(host, this.#debts, fault);
    this.#calls = new CallJudge(this.topics, this.#debts, this.marks, fault);
  }

  get answers(): number {
    return this.#answers;
  }

  carries(call: ListCall, last: Sent | undefined): Pick<Sent, "given" | "wishes" | "newer"> {
    const given = call.whole && this.#debts.lost?.isGiven === true ? this.#given : undefined;
    return {
      ...(given === undefined ? {} : { given }),
      ...this.topics.wishes.carries(call, last, given),
    };
  }

  get canRead(): boolean {
    return this.#debts.isSignedIn && this.#first !== undefined;
  }

  isSure(sent: Sent): boolean {
    return this.#debts.isSure(sent);
  }

  replaces(call: ListCall, sent: Sent): boolean {
    return this.#debts.replaces(call, sent);
  }

  takesReplaced(): void {
    this.#fault("rule 13: an answer to a list that a sign-in has replaced is taken");
  }

  begins(now: number, clock: number): void {
    this.topics.begins(now, clock);
    this.marks.begins();
    this.#isGone = false;
    this.#isAnswer = false;
    this.#isQuestion = false;
  }

  starts(): void {
    this.topics.starts();
    this.marks.starts();
    this.#debts.starts(this.#host.disk.isNew);
    this.#seen = 0;
    this.#first = undefined;
    this.#isRunning = false;
    this.#startAt = undefined;
    this.#given = new Set();
  }

  changesRights(): void {
    this.#debts.rights = true;
    this.#first = undefined;
  }

  answered(sent: Sent, answer: Answer): void {
    this.topics.isAnswered(sent.call);
    if (answer === "list_too_large") {
      this.#isTooLarge(sent);
      return;
    }
    this.#answers += 1;
    this.#startAt = answer.status === "stored" && sent.call.start ? sent.since : undefined;
    if (answer.status === "ended") return;
    if (answer.status === "no_list") {
      this.marks.hearsOfList(answer.last_write !== null);
      this.marks.hasNoList(this.#debts.hasNoList(sent.call, answer, this.topics.known));
    } else this.#hearsList(sent, answer);
  }

  #isTooLarge(sent: Sent): void {
    const [topic] = sent.call.add;
    this.#isAnswer = true;
    this.#debts.isTooLong(sent);
    this.tooLongCalls += 1;
    if (topic !== undefined && isFollowAlone(sent.call)) this.topics.wishes.refuses(topic, sent);
  }

  #hearsList(
    sent: Sent,
    answer: Extract<SessionListResult, { readonly status: "stored" | "changed" }>
  ): void {
    const { base, start, whole, came_by } = sent.call;
    const { list, gap } = answer;
    const named = { sent, ...(gap === undefined ? {} : { gap }) };
    this.#debts.hearsList(list, sent.since);
    if (answer.status === "stored") {
      this.#debts.isStored(sent, list.log_id);
      this.#takesIn(list, { ...named, stored: answer });
      return;
    }
    this.marks.hearsOfList(true);
    const isOther = base === null || base.log_id !== list.log_id;
    const isLower = !isOther && list.list_seq < base.list_seq;
    const known = this.topics.known;
    const isUnproved = isOther || (known !== undefined && known.cameBy !== list.came_by);
    const isByMark = isUnproved && !isLower && !whole && start && this.#host.disk.listWasAsked;
    const isAddBack = isLower || (isUnproved && whole) || isByMark;
    const isGiven = whole && sent.given !== undefined && came_by === (list.came_by ?? null);
    if (!isAddBack || isGiven) {
      this.#takesIn(list, { ...named, isAddBack: isAddBack || isGiven });
      return;
    }
    const saving = this.#host.saving;
    const endOut = this.#saves.find(
      ({ id, news }) => isEndOfMark(news) && (id === saving?.id || !news.listAskIsOver)
    );
    this.#debts.question = {
      waiting: { list, ...named, isAddBack },
      ...(isByMark && endOut !== undefined ? { endOut: endOut.id } : {}),
    };
  }

  #takesIn(list: SessionList, how: Taking): void {
    const { known } = this.topics;
    const isOtherLog = known !== undefined && known.log !== list.log_id;
    const place = heldAs(list);
    this.#isAnswer = true;
    this.#isRunning = true;
    this.#isQuestion = how.isAddBack === true;
    this.marks.takesIn(how.gap);
    this.topics.takesIn(list, how);
    if (how.stored !== undefined) {
      if (this.#first?.log !== place.log) this.#first = place;
    } else if (isOtherLog) {
      this.#debts.start = "yes";
    }
    this.#debts.takesIn(place);
  }

  gives(words: readonly TopicChange[] | "not-known"): void {
    const question = this.#debts.question;
    this.#debts.question = undefined;
    const isUnknown = words === "not-known";
    const known = isUnknown ? [] : words;
    this.topics.wishes.gives(known);
    this.#given = new Set(known.map(({ id }) => id));
    if (question?.waiting !== undefined)
      this.#takesIn(question.waiting.list, { ...question.waiting, isUnknown });
    else if (this.#debts.lost !== undefined) {
      this.#debts.lost.topics = known.map(({ topic }) => topic);
      this.#debts.lost.isGiven = true;
      this.#isGone = isUnknown;
      if (isUnknown) this.topics.forgetsAll(this.#debts.lost.cameBy);
    }
  }

  saved(entry: NewsEntry, now: number): void {
    this.topics.saved(entry, now);
    this.marks.saved(entry.id);
    const question = this.#debts.question;
    if (question?.waiting === undefined || question.endOut !== entry.id) return;
    this.#debts.question = undefined;
    const { list, isAddBack, ...named } = question.waiting;
    this.#takesIn(list, named);
  }

  saveFailed({ id, news }: NewsEntry): void {
    if (news.listAskIsOver && this.#debts.question?.endOut === id)
      this.#debts.question.endOut = undefined;
  }

  isPastGaps(): boolean {
    return this.marks.isPastGaps(this.canRead);
  }

  beats(
    mail: KnownMail,
    sent: { readonly at: number; readonly answers: number },
    call: OpenCall | undefined,
    now: number
  ): void {
    if (sent.answers !== this.#answers) {
      if (!mail.replaces_wanted || sent.at <= (this.#startAt ?? Infinity)) return;
      this.#startAt = undefined;
      this.#debts.mayStartAgain();
      return;
    }
    const open = call !== undefined && !this.#debts.isReplaced(call) ? call : undefined;
    const { since = Infinity, adds = new Set<string>() } = open ?? {};
    const isAbandoned = this.#debts.isAbandoned(since);
    this.topics.removals.beats(mail, sent.at, { topics: adds, isAbandoned }, this.#isRunning);
    this.#debts.beats(mail, this.topics.known, call, now, sent.at);
  }

  hearsOtherLog(log: string, now: number): boolean {
    return this.#debts.hearsOtherLog(log, this.topics.known, now);
  }

  sees(outside: Outside): void {
    this.#saves = outside.saves;
    this.#hears(outside.saves);
    this.marks.asksHost(outside);
    this.#calls.goes(outside);
    this.topics.goes(outside);
    this.#givesLive(outside);
  }

  rests(saves: readonly NewsEntry[], when: string): void {
    const { changes, listWasAsked } = this.#host.disk;
    const owed = this.#debts.owed(this.topics);
    if (owed !== undefined) this.#fault(`${owed} ${when}`);
    if (this.#debts.question !== undefined)
      this.#fault(`rule 7: the host's list stays asked ${when}`);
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
          readonly write: string;
          readonly topics: readonly string[];
          readonly off: readonly string[];
        }
      | undefined,
    when: string
  ): void {
    const { at } = this.#host.disk.savedList ?? {};
    if (at?.logId !== log || at.listSeq !== list?.seq || at.write !== list.write)
      this.#fault(`rule 13: the host's saved list is not the one in force ${when}`);
    this.topics.agrees(list ?? { topics: [], off: [] }, when);
  }

  #fault(what: string): void {
    if (!this.faults.includes(what)) this.faults.push(what);
  }

  #hears(saves: readonly NewsEntry[]): void {
    const fresh = saves.filter(({ id }) => id > this.#seen);
    const told = this.topics.hears(fresh);
    this.marks.hears(fresh, { ...told, isAnswer: this.#isAnswer, isQuestion: this.#isQuestion });
    this.marks.hearsMarks(fresh, saves, this.#isGone);
    this.#seen = Math.max(this.#seen, ...fresh.map(({ id }) => id));
  }

  #givesLive({ givesLive }: Outside): void {
    const first = this.#first;
    const known = this.topics.known;
    const logs = new Set([first?.log, known?.log, "l1", "l2", "another"]);
    for (const log of logs) {
      if (log === undefined) continue;
      for (const seq of new Set([
        0n,
        first?.seq ?? 0n,
        (first?.seq ?? 1n) - 1n,
        known?.seq ?? 0n,
      ])) {
        const wanted = first !== undefined && log === first.log && seq >= first.seq;
        if (givesLive(log, seq) !== wanted)
          this.#fault(
            wanted
              ? "rule 13: a live copy at the first-list threshold is not given"
              : "rule 13: a live copy without a stored threshold or below it is given"
          );
      }
    }
  }
}
