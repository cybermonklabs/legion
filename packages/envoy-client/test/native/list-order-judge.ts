import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry, TopicChange } from "../../src/native/session-news";
import { CallJudge, isFollowAlone } from "./list-order-call";
import { Debts } from "./list-order-debts";
import type { OpenCall, Outside, Place, Sent, Taking } from "./list-order-facts";
import type { ListHost } from "./list-order-host";
import { MarkJudge } from "./list-order-marks";
import type { Answer, KnownMail } from "./list-order-service";
import { TopicJudge } from "./list-order-topics";

/** Hands each event to the judges of its rules, and keeps the faults that they find. */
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
  #first?: Place;
  #isGone = false;
  #given: ReadonlySet<string> = new Set();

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
  get given(): ReadonlySet<string> {
    return this.#given;
  }

  /** A page is read only once the sign-in is stored. */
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
      this.marks.hasNoList();
      this.#debts.hasNoList(sent.call, this.topics.known?.topics ?? []);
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
    const { base, start, whole } = sent.call;
    const { list } = answer;
    this.#debts.hearsList(list, sent.since);
    if (answer.status === "stored") {
      this.#debts.isStored(sent, list.log_id);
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
    this.#debts.question = {
      waiting: { list, sent, isAddBack },
      ...(isByMark && saving?.news.listAskIsOver ? { endOut: saving.id } : {}),
    };
  }

  #takesIn(list: SessionList, how: Taking): void {
    const isOtherLog = this.topics.known !== undefined && this.topics.known.log !== list.log_id;
    const place = { log: list.log_id, seq: list.list_seq };
    this.#isAnswer = true;
    this.#isRunning = true;
    this.#isQuestion = how.isAddBack === true;
    this.topics.takesIn(list, how);
    if (how.stored !== undefined) {
      if (this.#first?.log !== place.log) this.#first = place;
    } else if (isOtherLog) {
      this.#debts.start = "yes";
    }
    this.#debts.takesIn(place);
  }

  /** The host has answered the question for its whole list. */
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
      this.#isGone = isUnknown;
      if (isUnknown) this.topics.forgetsAll();
    }
  }

  saved(entry: NewsEntry, now: number): void {
    this.topics.saved(entry, now);
    this.marks.saved(entry.id);
    const question = this.#debts.question;
    if (question?.waiting === undefined || question.endOut !== entry.id) return;
    this.#debts.question = undefined;
    this.#takesIn(question.waiting.list, { sent: question.waiting.sent });
  }

  saveFailed({ id }: NewsEntry): void {
    if (this.#debts.question?.endOut === id) this.#debts.question.endOut = undefined;
  }

  isPastGaps(): boolean {
    return this.marks.isPastGaps(this.canRead);
  }

  /** What a heartbeat's answer says counts only if it went out after the latest list answer. */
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
