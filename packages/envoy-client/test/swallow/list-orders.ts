import type { ListMoment } from "../../src/native-swallow/follows";
import type { TopicChange } from "../../src/native-swallow/session-news";
import type { OpenCall, Sent } from "./list-order-facts";
import { type Disk, ListHost } from "./list-order-host";
import { ListJudge } from "./list-order-judge";
import { ListLibrary } from "./list-order-library";
import { type Answer, type KnownMail, ListService } from "./list-order-service";

const TURNS_MAX = 80;

interface Try {
  readonly sent: Sent;
  answer?: Answer;
  isLate: boolean;
  isReplaced: boolean;
}

interface Beat {
  readonly at: number;
  readonly answers: number;
  readonly fence: ListMoment;
  readonly mail: KnownMail;
}

/** One program's list between a service that can lose, repeat and restore, other programs, and a host with a disk. */
export class ListOrder {
  readonly service = new ListService();
  readonly #host = new ListHost();
  readonly #judge = new ListJudge(this.#host);
  #library = new ListLibrary(this.#host.disk);
  #now = 0;
  #isBegun = false;
  #tries: readonly Try[] = [];
  #call?: OpenCall & { readonly adds: Set<string>; signInAt?: number };
  #beats: readonly Beat[] = [];

  get faults(): readonly string[] {
    return this.#judge.faults;
  }
  get isHostAsked(): boolean {
    return this.#library.isHostAsked;
  }
  get isRemovalTold(): boolean {
    return this.#judge.topics.isTelling;
  }

  /** An act that cannot happen now says so, and changes nothing. */
  play(act: (one: ListOrder) => boolean): boolean {
    this.#now += 1;
    this.#judge.begins(this.#now);
    if (!act(this)) return false;
    this.#isBegun = true;
    if (!this.#judge.marks.hasGap) this.#library.gapsAreSaved();
    const isOut = this.#call !== undefined;
    const next = this.#library.offers(isOut);
    const last = this.#tries.filter(({ isLate }) => !isLate).at(-1)?.sent.call;
    if (this.#library.isHostAsked) this.#host.isAsked();
    this.#judge.sees({
      saves: this.#library.saves,
      isHostAsked: this.#library.isHostAsked,
      isOut,
      givesLive: (log, list) => this.#library.givesLive(log, list),
      ...(next === undefined ? {} : { next }),
      ...(last === undefined ? {} : { last }),
    });
    return true;
  }

  /** Nothing fails any more and all answer: first without a word from outside, then with a heartbeat, then on a new
   * connection. */
  heals(): void {
    this.service.recovers();
    this.#settles();
    this.#judge.rests(this.#library.saves, "by itself");
    for (const when of ["after a heartbeat", "on a new connection"]) {
      if (when === "on a new connection") this.play((one) => one.connects("breaks"));
      this.#beats = [];
      this.play((one) => one.beats());
      this.play((one) => one.isBeaten());
      this.#settles();
      this.#judge.rests(this.#library.saves, when);
      this.#judge.agrees(this.service.log, this.service.list, when);
    }
  }

  #settles(): void {
    const ways: readonly ((one: ListOrder) => boolean)[] = [
      (one) => one.judges("oldest"),
      (one) => one.isAnswered("oldest"),
      (one) => one.isAnsweredAgain(),
      (one) => one.gives(true),
      (one) => one.asks(false),
      (one) => one.asks(true),
      (one) => one.saves(),
      (one) => one.hasSaved(),
      (one) => one.hasGap(false),
      (one) => one.isPastGaps(),
    ];
    for (let turn = 0; turn < TURNS_MAX; turn += 1) {
      const isMoved = ways.some((act) => this.play(act));
      if (!isMoved) return;
    }
    this.#judge.neverRests();
  }

  startsNew(): boolean {
    if (this.#isBegun) return false;
    this.service.forgets();
    this.#host.startsNew();
    return this.#starts(this.#host.disk);
  }

  startsMarked(): boolean {
    return !this.#isBegun && this.#starts({ ...this.#host.disk, listWasAsked: true });
  }

  startsAgain(hasList: boolean): boolean {
    const { savedList, ...rest } = this.#host.disk;
    if (!hasList && savedList === undefined) return false;
    return this.#starts(hasList ? this.#host.disk : rest);
  }

  #starts(disk: Disk): boolean {
    this.#host.starts(disk);
    this.#library = new ListLibrary(disk);
    this.#leaves();
    this.#judge.starts();
    return true;
  }

  connects(why: "breaks" | "rights"): boolean {
    this.#leaves();
    if (why === "breaks") this.#library.reconnect();
    else {
      this.#judge.changesRights();
      this.#library.signIn("rights");
    }
    return true;
  }

  #leaves(): void {
    this.#tries = [];
    this.#beats = [];
    this.#call = undefined;
  }

  wants(topic: string, kind: TopicChange["kind"]): boolean {
    const word = this.#host.wants(topic, kind);
    this.#judge.topics.wants(word);
    this.#library.change([word]);
    return true;
  }

  asks(isAgain: boolean): boolean {
    if (isAgain !== (this.#call !== undefined)) return false;
    const call = this.#library.sends(isAgain);
    if (call === undefined) return false;
    this.#call ??= { since: this.#now, adds: new Set() };
    if (call.start) this.#call.signInAt ??= this.#now;
    for (const topic of call.add) this.#call.adds.add(topic);
    const wishes = new Set(this.#judge.topics.wishes.waiting.map(({ id }) => id));
    const given = call.whole ? this.#judge.given : new Set<string>();
    const sent = { call, at: this.#now, since: this.#call.since, wishes, given };
    for (const one of this.#tries) one.isReplaced ||= this.#judge.replaces(call, one.sent);
    this.#tries = [...this.#tries, { sent, isLate: false, isReplaced: false }];
    return true;
  }

  judges(which: "oldest" | "newest"): boolean {
    const one = this.#tries
      .filter(({ answer }) => answer === undefined)
      .at(which === "oldest" ? 0 : -1);
    if (one === undefined) return false;
    one.answer = this.service.judges(one.sent.call);
    return true;
  }

  isAnswered(which: "oldest" | "second"): boolean {
    return this.#answers(this.#onTheWay(false)[which === "oldest" ? 0 : 1]);
  }

  isAnsweredAgain(): boolean {
    return this.#answers(this.#onTheWay(true)[0]);
  }

  loses(): boolean {
    return this.#drops(this.#tries.find(({ answer }) => answer !== undefined));
  }

  #onTheWay(isLate: boolean): readonly Try[] {
    return this.#tries.filter((one) => one.answer !== undefined && one.isLate === isLate);
  }

  #drops(one: Try | undefined): boolean {
    this.#tries = this.#tries.filter((other) => other !== one);
    return one !== undefined;
  }

  #answers(one: Try | undefined): boolean {
    if (one?.answer === undefined) return false;
    this.#drops(one);
    const before = this.#library.answers;
    this.#library.answer(one.sent.call, one.answer, this.#host.saving?.id);
    const isTaken = this.#library.answers !== before;
    if (one.isReplaced && isTaken) this.#judge.takesReplaced();
    if (one.isLate || one.isReplaced || !(this.#judge.isSure(one.sent) || isTaken)) return true;
    for (const other of this.#tries) other.isLate = true;
    this.#call = undefined;
    this.#judge.answered(one.sent, one.answer);
    return true;
  }

  gives(isKnown: boolean): boolean {
    const words = this.#host.gives(isKnown);
    if (words === undefined) return false;
    this.#judge.gives(words);
    this.#library.whole(words);
    return true;
  }

  putsOff(): boolean {
    return this.#host.putsOff();
  }

  saves(): boolean {
    const [first] = this.#library.saves;
    if (this.#host.saving !== undefined || first === undefined) return false;
    this.#judge.marks.goesOut(first);
    this.#host.gets(first);
    return true;
  }

  hasSaved(): boolean {
    const entry = this.#host.saves();
    if (entry === undefined) return false;
    this.#judge.saved(entry, this.#now);
    if (this.#library.saves.some(({ id }) => id === entry.id)) this.#library.saved(entry.id);
    return true;
  }

  hasNotSaved(): boolean {
    const entry = this.#host.fails();
    if (entry === undefined) return false;
    this.#judge.saveFailed(entry);
    this.#library.saveFailed(entry.id);
    return true;
  }

  beats(): boolean {
    const { moment: fence } = this.#library;
    const { answers } = this.#judge;
    this.#beats = [...this.#beats, { at: this.#now, answers, fence, mail: this.service.beats() }];
    return true;
  }

  isBeaten(): boolean {
    const [beat, ...rest] = this.#beats;
    if (beat === undefined) return false;
    this.#beats = rest;
    this.#judge.beats(beat.mail, beat, this.#call, this.#now);
    this.#library.heartbeat(beat.fence, beat.mail);
    return true;
  }

  hearsOtherLog(): boolean {
    if (!this.#judge.hearsOtherLog(this.service.log, this.#now)) return false;
    this.#library.signIn("log");
    return true;
  }

  hasGap(isShown: boolean): boolean {
    if (this.#judge.marks.hasGap === isShown || (isShown && !this.#judge.canRead)) return false;
    this.#judge.marks.hasGap = isShown;
    return true;
  }

  isPastGaps(): boolean {
    if (!this.#judge.isPastGaps()) return false;
    this.#library.pastGaps();
    return true;
  }
}
