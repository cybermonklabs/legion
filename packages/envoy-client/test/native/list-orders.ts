import type { TopicChange } from "../../src/native/session-news";
import { ListClock } from "./list-order-clock";
import type { OpenCall, Sent } from "./list-order-facts";
import { type Disk, ListHost } from "./list-order-host";
import { ListJudge } from "./list-order-judge";
import { ListLibrary } from "./list-order-library";
import { ListService } from "./list-order-service";
import { type Beat, ListWire, type Try } from "./list-order-wire";

const TURNS_MAX = 100;

export class ListOrder {
  readonly service = new ListService();
  readonly #host = new ListHost();
  readonly #judge = new ListJudge(this.#host);
  readonly #clock = new ListClock();
  readonly #wire = new ListWire();
  readonly #Library: typeof ListLibrary;
  #library: ListLibrary;
  #now = 0;
  #isBegun = false;
  #call?: OpenCall & { readonly adds: Set<string>; signInAt?: number; last?: Sent };

  constructor(Library: typeof ListLibrary = ListLibrary) {
    this.#Library = Library;
    this.#library = new Library(this.#host.disk);
  }

  get faults(): readonly string[] {
    return this.#judge.faults;
  }
  get isHostAsked(): boolean {
    return this.#library.isHostAsked;
  }
  get isRemovalTold(): boolean {
    return this.#judge.topics.isTelling;
  }

  play(act: (one: ListOrder) => boolean): boolean {
    this.#now += 1;
    this.#judge.begins(this.#now, this.#clock.now);
    if (!act(this)) return false;
    this.#isBegun = true;
    if (!this.#judge.marks.hasGap) this.#library.gapsAreSaved();
    const isOut = this.#call !== undefined;
    const canSend = this.#clock.canSend;
    const next = canSend ? this.#library.offers(isOut, this.#clock.now) : undefined;
    const last = this.#call?.last?.call;
    if (this.#library.isHostAsked) this.#host.isAsked();
    this.#judge.sees({
      saves: this.#library.saves,
      isHostAsked: this.#library.isHostAsked,
      isOut,
      canSend,
      givesLive: (log, list) => this.#library.givesLive(log, list),
      ...(next === undefined ? {} : { next }),
      ...(last === undefined ? {} : { last }),
    });
    return true;
  }

  advances(ms: number): boolean {
    this.#clock.advances(ms);
    this.#judge.topics.wishes.at(this.#clock.now);
    return true;
  }

  heals(): void {
    this.service.recovers();
    this.#settles();
    this.#judge.rests(this.#library.saves, "by itself");
    for (const when of ["after a heartbeat", "on a new connection"]) {
      if (when === "on a new connection") this.play((one) => one.connects("breaks"));
      this.#wire.beats = [];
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
      (one) => one.#waits(),
    ];
    for (let turn = 0; turn < TURNS_MAX; turn += 1) if (!ways.some((act) => this.play(act))) return;
    this.#judge.neverRests();
  }

  #waits(): boolean {
    const wait = Math.max(this.#clock.waitsFor, this.#judge.topics.wishes.waitsFor);
    return wait > 0 && this.advances(wait);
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
    this.#library = new this.#Library(disk);
    this.#wire.leaves(true);
    this.#call = undefined;
    this.#clock.answered();
    this.#judge.starts();
    return true;
  }
  connects(why: "breaks" | "rights"): boolean {
    this.#wire.leaves();
    this.#call = undefined;
    this.#clock.reconnects();
    if (why === "breaks") this.#library.reconnect();
    else {
      this.#judge.changesRights();
      this.#library.signIn("rights");
    }
    return true;
  }
  wants(topic: string, kind: TopicChange["kind"]): boolean {
    const word = this.#host.wants(topic, kind);
    if (word === undefined) return false;
    this.#judge.topics.wants(word);
    this.#library.change([word]);
    return true;
  }

  asks(isAgain: boolean): boolean {
    if (!this.#clock.canSend || isAgain !== (this.#call !== undefined)) return false;
    const call = this.#library.sends(isAgain, this.#clock.now);
    if (call === undefined) return false;
    this.#call ??= { since: this.#now, adds: new Set() };
    if (call.start) this.#call.signInAt ??= this.#now;
    for (const topic of call.add) this.#call.adds.add(topic);
    const previous = this.#call.last;
    this.#judge.topics.tries(call);
    const given = call.whole ? this.#judge.given : undefined;
    const carried = this.#judge.topics.wishes.carries(call, previous, given);
    const sent: Sent = {
      call,
      at: this.#now,
      since: this.#call.since,
      ...(given === undefined ? {} : { given }),
      ...carried,
    };
    this.#call.last = sent;
    for (const one of this.#wire.tries) one.isReplaced ||= this.#judge.replaces(call, one.sent);
    this.#wire.tries.push({
      sent,
      connection: this.#wire.connection,
      isLate: false,
      isReplaced: false,
    });
    this.#clock.sent();
    return true;
  }
  judges(which: "oldest" | "newest"): boolean {
    const one = this.#wire.tries
      .filter(({ answer }) => answer === undefined)
      .at(which === "oldest" ? 0 : -1);
    if (one === undefined) return false;
    one.answer = this.service.judges(one.sent.call);
    return true;
  }
  isAnswered(which: "oldest" | "second"): boolean {
    return this.#answers(this.#wire.takesTry(which));
  }
  isAnsweredAgain(): boolean {
    return this.#answers(this.#wire.takesTry("late"));
  }
  loses(): boolean {
    const one = this.#wire.tries.find(({ answer }) => answer !== undefined);
    this.#wire.tries = this.#wire.tries.filter((other) => other !== one);
    return one !== undefined;
  }
  #answers(one: Try | undefined): boolean {
    if (one?.answer === undefined) return false;
    if (one.connection !== this.#wire.connection) return true;
    const before = this.#library.answers;
    this.#library.answer(one.sent.call, one.answer, this.#host.saving?.id, this.#clock.now);
    const isTaken = this.#library.answers !== before;
    if (one.isReplaced && isTaken) this.#judge.takesReplaced();
    if (one.isLate || one.isReplaced || !(this.#judge.isSure(one.sent) || isTaken)) return true;
    for (const other of this.#wire.tries) other.isLate = true;
    this.#call = undefined;
    this.#clock.answered();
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
  preparesWhole(isKnown: boolean): boolean {
    return this.#host.preparesWhole(isKnown);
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
    this.#library.saveFailed();
    return true;
  }

  beats(): boolean {
    this.#wire.beats.push({
      at: this.#now,
      answers: this.#judge.answers,
      tooLongCalls: this.#judge.tooLongCalls,
      fence: this.#library.moment,
      connection: this.#wire.connection,
    });
    return true;
  }
  judgesBeat(newest = false): boolean {
    const beat = this.#wire.beats.filter(({ mail }) => mail === undefined).at(newest ? -1 : 0);
    if (beat === undefined) return false;
    beat.mail = this.service.beats();
    return true;
  }
  isBeaten(newest = false): boolean {
    if (!this.#wire.beats.some(({ mail }) => mail !== undefined)) this.judgesBeat(newest);
    return this.#hears(this.#wire.takesBeat(newest));
  }
  #hears(beat: Beat | undefined): boolean {
    if (beat?.mail === undefined) return false;
    if (beat.connection !== this.#wire.connection) return true;
    if (beat.tooLongCalls !== this.#judge.tooLongCalls) return true;
    this.#judge.beats(beat.mail, beat, this.#call, this.#now);
    this.#library.heartbeat(beat.fence, beat.mail);
    return true;
  }
  losesBeat(): boolean {
    return this.#wire.losesBeat();
  }
  repeatsBeat(): boolean {
    return this.#hears(this.#wire.lastBeat);
  }
  hearsLog(isOld: boolean): boolean {
    const log = isOld ? this.service.logBefore : this.service.log;
    if (log === undefined) return false;
    this.#judge.hearsOtherLog(log, this.#now);
    this.#library.hearsLog(log);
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
