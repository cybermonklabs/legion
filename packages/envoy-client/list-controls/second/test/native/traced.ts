import type { HeartbeatMail, SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import {
  askEndFailed,
  change,
  endAsk,
  type Follows,
  heartbeat,
  type ListCall,
  newFollows,
  pastGaps,
  reconnect,
  retryList,
  saveNews,
  signIn,
  startList,
} from "../../src/native/follows";
import { takeAnswer, wholeList } from "../../src/native/list-answer";
import { isNext, newMailbox } from "../../src/native/mailbox";
import type { NewsEntry, SessionNews, TopicChange } from "../../src/native/session-news";

const AFTER_ANY_WAIT = 100_000_000;
const MOST_AHEAD = 1_000_000n;
const T = "t";
const U = "u";
const CLOSED = "private_project";
const ELSEWHERE = "changed_elsewhere";

type Answer = SessionListResult | "list_too_large";
type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;
type Owed = "no" | "may" | "yes";

interface Disk {
  readonly changes: readonly TopicChange[];
  readonly isNew: boolean;
  readonly listWasAsked: boolean;
  readonly savedList?: NonNullable<SessionNews["list"]>;
}
interface LostList {
  readonly base: ListCall["base"];
  topics?: readonly string[];
}
interface Stored {
  readonly seq: bigint;
  readonly topics: readonly string[];
  readonly off: readonly string[];
}
interface Try {
  readonly serial: number;
  readonly call: ListCall;
  readonly wishes: ReadonlySet<string>;
  readonly wholeWishes?: ReadonlySet<string>;
  answer?: Answer;
  isLate: boolean;
}
interface Known {
  readonly log: string;
  readonly seq: bigint;
  readonly topics: readonly string[];
}
interface Due {
  list?: SessionList;
  isGone: boolean;
  readonly answered: Set<string>;
  readonly mayAnswer: Set<string>;
  readonly restored: Set<string>;
  readonly mayRestore: Set<string>;
  readonly added: Set<string>;
  readonly mayOn: Set<string>;
  readonly off: Set<string>;
  readonly mayOff: Set<string>;
  readonly refused: Set<string>;
  readonly created: Set<string>;
}

export const EVENTS = [
  "the program is the first of a new session",
  "the host follows t",
  "the host ends t",
  "the host follows u",
  "the host ends u",
  "the list is asked",
  "the list is asked once more",
  "the list is judged",
  "the newest try is judged",
  "the list is answered",
  "the newest try is answered",
  "a second answer to the same request arrives",
  "an answer is lost",
  "the save goes out",
  "the save succeeds",
  "the save fails",
  "the host gives its whole list",
  "the host does not know its list",
  "another program signs in",
  "another program follows t",
  "another program ends t",
  "another program follows u",
  "another program ends u",
  "the service takes t off",
  "t is open again",
  "u cannot be judged",
  "u can be judged",
  "a list has room for one topic",
  "a list has room for all",
  "the list is lost",
  "the log goes back by one list",
  "the log goes far back",
  "the log comes back under another name",
  "both stores come back under another name",
  "the records of the session are restored",
  "a heartbeat goes out",
  "the heartbeat is answered",
  "a live copy names another log",
  "the rights change",
  "the connection breaks",
  "the program starts again",
  "the program starts again without its saved list",
  "a page shows a gap",
  "the gap is saved",
  "a page is past the gaps",
] as const;
export type Event = (typeof EVENTS)[number];

/** The events that a wish needs from the host's word to the saved answer: a random order draws them more often. */
export const ONWARD: readonly Event[] = [
  "the list is asked",
  "the list is judged",
  "the list is answered",
  "the save goes out",
  "the save succeeds",
  "the host gives its whole list",
  "a heartbeat goes out",
  "the heartbeat is answered",
];

/** The events that meet a question to the host: a random order draws them more often while the host is asked. */
export const WHILE_ASKED: readonly Event[] = [
  "the host follows t",
  "the host ends t",
  "the host follows u",
  "the host ends u",
  "the host gives its whole list",
  "the host does not know its list",
  "the rights change",
  "a heartbeat goes out",
  "the heartbeat is answered",
];

class Library {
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
  get isHostAsked(): boolean {
    return (this.#state as any).whole === "wanted";
  }

  offers(isAgain: boolean): ListCall | undefined {
    return this.#next(isAgain)?.call;
  }
  sends(isAgain: boolean): void {
    this.#state = this.#next(isAgain)?.state ?? this.#state;
  }
  #next(isAgain: boolean): { readonly state: Follows; readonly call: ListCall } | undefined {
    return startList(isAgain ? retryList(this.#state) : this.#state, AFTER_ANY_WAIT);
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
    this.#state = askEndFailed(this.#state, id);
  }
  signIn(why: "rights" | "log"): void {
    this.#state = signIn(this.#state, why);
  }
  reconnect(): void {
    this.#state = reconnect(this.#state);
  }
  heartbeat(answers: number, mail: KnownMail): void {
    this.#state = heartbeat(this.#state, answers, mail);
  }
  pastGaps(): void {
    this.#state = pastGaps(this.#state);
  }
  gapsAreSaved(): void {
    this.#state = endAsk(this.#state);
  }

  givesLive(log: string, list: bigint): boolean {
    const at = { seq: 1n, log_seq: 1n, log_id: log };
    const next = isNext(
      { ...newMailbox("s"), store: "m1", reading: "stands" },
      {
        mailbox_id: "m1",
        copy: {
          ...at,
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

class Service {
  log = "l1";
  list: Stored | undefined = { seq: 2_000_010n, topics: [T], off: [] };
  wantsReplaces = false;
  isNarrow = false;
  readonly closed = new Set<string>();
  readonly unjudged = new Set<string>();
  #before: Stored[] = [{ seq: 2_000_000n, topics: [U], off: [] }];
  #highest = 2_000_010n;
  #wantsAll = false;

  forgets(): boolean {
    if (this.list === undefined) return false;
    this.list = undefined;
    this.#before = [];
    return true;
  }

  goesBack(): boolean {
    if (this.#before.length === 0) return false;
    this.list = this.#before.pop();
    return true;
  }

  goesFarBack(): boolean {
    if (this.#highest <= MOST_AHEAD) return false;
    this.#highest = 9n;
    this.list = { seq: 9n, topics: [], off: [] };
    this.#before = [];
    return true;
  }

  isRenamed(isRestored: boolean): boolean {
    if (isRestored) this.list = this.#before.pop();
    this.#wantsAll ||= isRestored;
    this.log = `l${Number(this.log.slice(1)) + 1}`;
    this.#highest = 8n;
    if (this.list !== undefined) this.list = { ...this.list, seq: 8n };
    this.#before = [];
    return true;
  }

  writes(topics: readonly string[], off: readonly string[]): boolean {
    if (this.list !== undefined) this.#before.push(this.list);
    this.#highest += 1n;
    this.list = { seq: this.#highest, topics, off };
    this.#wantsAll = false;
    return true;
  }

  isChangedByAnother(topic: string, isFollowed: boolean): boolean {
    const { topics = [], off = [] } = this.list ?? {};
    if (topics.includes(topic) === isFollowed || (isFollowed && this.closed.has(topic)))
      return false;
    return this.writes(
      isFollowed ? [...topics, topic] : topics.filter((one) => one !== topic),
      off.filter((one) => one !== topic)
    );
  }

  takesOff(topic: string): boolean {
    if (!this.list?.topics.includes(topic)) return false;
    this.closed.add(topic);
    const { topics, off } = this.list;
    return this.writes(
      topics.filter((one) => one !== topic),
      [...off, topic]
    );
  }

  judges({ base, start, whole, add, remove, saved }: ListCall): Answer {
    const own =
      base?.log_id === this.log && base.list_seq <= this.#highest + MOST_AHEAD
        ? base.list_seq
        : undefined;
    const isLost =
      this.list === undefined || (own === undefined ? this.#wantsAll : own > this.list.seq);
    if (isLost && !whole) return { status: "no_list" };
    if (!isLost && (whole || own !== this.list?.seq))
      return { status: "changed", list: this.shows(), context_id: "rights" };
    const before = whole ? [] : (this.list?.topics ?? []);
    const refused = add
      .filter((topic) => this.closed.has(topic))
      .map((topic) => ({ topic, reason: CLOSED }));
    const later = add.filter(
      (topic) => this.unjudged.has(topic) && !this.closed.has(topic) && !before.includes(topic)
    );
    const topics = [...new Set([...before, ...add])].filter(
      (topic) => !remove.includes(topic) && !this.closed.has(topic) && !later.includes(topic)
    );
    if (this.isNarrow && topics.length > 1 && topics.length > before.length) {
      if (!whole) return "list_too_large";
      refused.push(...topics.splice(1).map((topic) => ({ topic, reason: "list_full" })));
    }
    const named = [...saved, ...add, ...remove];
    const off = [
      ...new Set([...(this.list?.off ?? []), ...before.filter((topic) => this.closed.has(topic))]),
    ];
    this.writes(topics, whole ? [] : off.filter((one) => !named.includes(one)));
    if (start) this.wantsReplaces = false;
    return {
      status: "stored",
      list: this.shows(),
      added: [],
      refused,
      ...(later.length > 0 ? { later: { topics: later, retry_after_ms: 1_000 } } : {}),
    };
  }

  shows(): SessionList {
    const { seq, topics, off } = this.list ?? { seq: 0n, topics: [], off: [] };
    return {
      log_id: this.log,
      list_seq: seq,
      list_id: `${this.log}.${seq}`,
      topics,
      leaves_out: [],
      taken_off: this.#off(off),
    };
  }

  beats(): KnownMail {
    return {
      state: "known",
      mailbox_id: "m1",
      log_id: this.log,
      list_seq: this.list?.seq ?? null,
      list_read: true,
      newest: new Map([["s", 0n]]),
      taken_off: this.#off(this.list?.off ?? []),
      gaps: false,
      given_again: false,
      replaces_wanted: this.wantsReplaces,
    };
  }

  #off(topics: readonly string[]): ReadonlyMap<string, readonly string[]> {
    return new Map(topics.length > 0 ? [[CLOSED, topics]] : []);
  }
}

const nothingDue = (): Due => ({
  isGone: false,
  answered: new Set(),
  mayAnswer: new Set(),
  restored: new Set(),
  mayRestore: new Set(),
  added: new Set(),
  mayOn: new Set(),
  off: new Set(),
  mayOff: new Set(),
  refused: new Set(),
  created: new Set(),
});

const offWord = (topic: string, reason: string): string => `${topic} ${reason}`;

/** One program's list between a service that can lose, repeat and restore, other programs, and a host with a disk. */
export class ListOrder {
  readonly faults: string[] = [];
  #isBegun = false;
  #disk: Disk = {
    changes: [],
    isNew: false,
    listWasAsked: false,
    savedList: { topics: [T], leavesOut: [], at: { logId: "l1", listSeq: 2_000_010n } },
  };
  #library = new Library(this.#disk);
  readonly #service = new Service();
  #ids = 0;

  #follows = new Set([T]);
  readonly #unproved = new Set<string>();

  #serial = 0;
  #tries: Try[] = [];
  #isOut = false;
  #saving?: NewsEntry;
  #beats: { readonly answers: number; readonly fence: number; readonly mail: KnownMail }[] = [];
  #answers = 0;
  #hasGap = false;

  #due = nothingDue();
  #seen = 0;
  #start: Owed = "yes";
  #rights = false;
  #query: Owed = "no";
  #heardNumber?: { readonly log: string; readonly seq: bigint | null; readonly base: bigint };
  #nullBase: Owed = "no";
  #doubtful = 0;
  #lost?: LostList;
  #question?: { readonly list?: SessionList };
  readonly #holding = new Map<number, string>();
  readonly #words = new Map<string, Owed>();
  readonly #told = new Set<string>();
  #known?: Known = { log: "l1", seq: 2_000_010n, topics: [T] };
  #first?: Omit<Known, "topics">;
  #isStored = false;
  #beganNew = false;
  #isPast = false;
  #wholeWishes?: ReadonlySet<string>;
  #changedLog = false;
  #wishes: readonly TopicChange[] = [];
  readonly #settled = new Set<string>();
  readonly #heardRefused = new Set<string>();
  readonly #restoring = new Set<string>();

  get isHostAsked(): boolean {
    return this.#library.isHostAsked;
  }

  play(event: Event): boolean {
    this.#due = nothingDue();
    if (!this.#play(event)) return false;
    console.log("  -", event);
    this.#isBegun = true;
    if (!this.#hasGap) this.#library.gapsAreSaved();
    this.#hears();
    this.#asksHost();
    this.#goes();
    this.#gives();
    return true;
  }

  /** Nothing fails any more and all answer: first without a word from outside, then with a heartbeat, then on a new
   * connection. */
  heals(): void {
    this.#service.isNarrow = false;
    this.#service.unjudged.clear();
    this.#settles();
    this.#rests("by itself");
    for (const event of [undefined, "the connection breaks"] as const) {
      if (event !== undefined) this.play(event);
      this.#beats = [];
      this.play("a heartbeat goes out");
      this.play("the heartbeat is answered");
      this.#settles();
      const when = event === undefined ? "after a heartbeat" : "on a new connection";
      this.#rests(when);
      this.#agrees(when);
    }
  }

  #play(event: Event): boolean {
    const service = this.#service;
    switch (event) {
      case "the program is the first of a new session":
        return this.#isFirst();
      case "the host follows t":
        return this.#wants(T, "follow");
      case "the host ends t":
        return this.#wants(T, "unfollow");
      case "the host follows u":
        return this.#wants(U, "follow");
      case "the host ends u":
        return this.#wants(U, "unfollow");
      case "the list is asked":
        return !this.#isOut && this.#asks();
      case "the list is asked once more":
        return this.#isOut && this.#asks();
      case "the list is judged":
        return this.#judges(this.#tries.find(({ answer }) => answer === undefined));
      case "the newest try is judged":
        return this.#judges(this.#tries.filter(({ answer }) => answer === undefined).at(-1));
      case "the list is answered":
        return this.#answered(this.#onTheWay(false)[0]);
      case "the newest try is answered":
        return this.#answered(this.#onTheWay(false)[1]);
      case "a second answer to the same request arrives":
        return this.#answered(this.#onTheWay(true)[0]);
      case "an answer is lost":
        return this.#drops(this.#tries.find(({ answer }) => answer !== undefined));
      case "the save goes out":
        return this.#saves();
      case "the save succeeds":
        return this.#hasSaved();
      case "the save fails":
        return this.#hasNotSaved();
      case "the host gives its whole list":
        return this.#givesWhole(true);
      case "the host does not know its list":
        return this.#givesWhole(false);
      case "another program signs in":
        return service.writes(service.list?.topics ?? [], service.list?.off ?? []);
      case "another program follows t":
        return service.isChangedByAnother(T, true);
      case "another program ends t":
        return service.isChangedByAnother(T, false);
      case "another program follows u":
        return service.isChangedByAnother(U, true);
      case "another program ends u":
        return service.isChangedByAnother(U, false);
      case "the service takes t off":
        return service.takesOff(T);
      case "t is open again":
        return service.closed.delete(T);
      case "u cannot be judged":
        return !service.unjudged.has(U) && service.unjudged.add(U).has(U);
      case "u can be judged":
        return service.unjudged.delete(U);
      case "a list has room for one topic":
      case "a list has room for all": {
        const isNarrow = event === "a list has room for one topic";
        if (service.isNarrow === isNarrow) return false;
        service.isNarrow = isNarrow;
        return true;
      }
      case "the list is lost":
        return service.forgets();
      case "the log goes back by one list":
        return service.goesBack();
      case "the log goes far back":
        return service.goesFarBack();
      case "the log comes back under another name":
        return service.isRenamed(false);
      case "both stores come back under another name":
        return service.isRenamed(true);
      case "the records of the session are restored":
        if (service.wantsReplaces) return false;
        service.wantsReplaces = true;
        return true;
      case "a heartbeat goes out":
        this.#beats.push({
          answers: this.#answers,
          fence: this.#library.answers,
          mail: service.beats(),
        });
        return true;
      case "the heartbeat is answered":
        return this.#beat();
      case "a live copy names another log":
        return this.#hearsOtherLog();
      case "the rights change":
        return this.#connects(true);
      case "the connection breaks":
        return this.#connects(false);
      case "the program starts again":
        return this.#starts(this.#disk);
      case "the program starts again without its saved list": {
        const { savedList, ...rest } = this.#disk;
        return savedList !== undefined && this.#starts(rest);
      }
      case "a page shows a gap":
        if (!this.#canRead() || this.#hasGap) return false;
        this.#hasGap = true;
        return true;
      case "the gap is saved":
        if (!this.#hasGap) return false;
        this.#hasGap = false;
        return true;
      case "a page is past the gaps":
        if (!this.#canRead() || this.#isPast) return false;
        this.#isPast = true;
        this.#library.pastGaps();
        return true;
    }
  }

  #fault(what: string): void {
    if (!this.faults.includes(what)) {
      console.log("       FAULT", what);
      this.faults.push(what);
    }
  }

  #settles(): void {
    for (let turn = 0; turn < 80; turn += 1) {
      const moved =
        this.play("the list is judged") ||
        this.play("the list is answered") ||
        this.play("a second answer to the same request arrives") ||
        this.play("the host gives its whole list") ||
        this.play("the list is asked") ||
        this.play("the list is asked once more") ||
        this.play("the save goes out") ||
        this.play("the save succeeds") ||
        this.play("the gap is saved") ||
        this.play("a page is past the gaps");
      if (!moved) return;
    }
    this.#fault("rule 7: the list never comes to rest");
  }

  #rests(when: string): void {
    const owed = this.#owed();
    if (owed !== undefined) this.#fault(`${owed} ${when}`);
    if (this.#question !== undefined) this.#fault(`rule 7: the host's list stays asked ${when}`);
    if (this.#disk.changes.length > 0)
      this.#fault(`rule 7: a wish has no saved answer in the end ${when}`);
    if (this.#library.saves.length > 0) this.#fault(`rule 10: a save stays behind ${when}`);
    if (this.#disk.listWasAsked) this.#fault(`rule 9: the mark never ends ${when}`);
  }

  #agrees(when: string): void {
    const { topics = [], off = [], seq } = this.#service.list ?? {};
    const saved = this.#disk.savedList;
    if (saved?.at.logId !== this.#service.log || saved.at.listSeq !== seq)
      this.#fault(`rule 13: the host's saved list is not the one in force ${when}`);
    for (const topic of this.#follows)
      if (!topics.includes(topic) && !this.#unproved.has(topic))
        this.#fault(`rule 7: a topic of the host is gone without a word ${when}`);
    for (const topic of topics)
      if (!this.#follows.has(topic) && !this.#unproved.has(topic))
        this.#fault(`rule 10: a topic is followed without the host's knowledge ${when}`);
    if (off.length > 0) this.#fault(`rule 10: the service still waits for "saved" ${when}`);
  }

  #isFirst(): boolean {
    if (this.#isBegun) return false;
    this.#follows.clear();
    this.#service.forgets();
    return this.#starts({ changes: [], isNew: true, listWasAsked: false });
  }

  #starts(disk: Disk): boolean {
    this.#disk = disk;
    this.#library = new Library(disk);
    this.#leaves();
    this.#saving = undefined;
    this.#restoring.clear();
    this.#hasGap = false;
    this.#seen = 0;
    this.#start = "yes";
    this.#rights = false;
    this.#query = "no";
    this.#heardNumber = undefined;
    this.#nullBase = "no";
    this.#heardRefused.clear();
    this.#lost = undefined;
    this.#question = undefined;
    this.#holding.clear();
    this.#words.clear();
    this.#told.clear();
    this.#known =
      disk.savedList === undefined
        ? undefined
        : {
            log: disk.savedList.at.logId,
            seq: disk.savedList.at.listSeq,
            topics: disk.savedList.topics,
          };
    this.#first = undefined;
    this.#isStored = false;
    this.#beganNew = disk.isNew;
    this.#wholeWishes = undefined;
    this.#changedLog = false;
    this.#isPast = false;
    this.#wishes = disk.changes;
    this.#settled.clear();
    return true;
  }

  #leaves(): void {
    this.#tries = [];
    this.#beats = [];
    this.#isOut = false;
  }

  #connects(isNewRights: boolean): boolean {
    this.#leaves();
    if (!isNewRights) {
      this.#library.reconnect();
      return true;
    }
    this.#rights = true;
    this.#first = undefined;
    this.#library.signIn("rights");
    return true;
  }

  #canRead(): boolean {
    return (
      this.#start === "no" && !this.#rights && this.#lost === undefined && this.#first !== undefined
    );
  }

  #open(): readonly TopicChange[] {
    return this.#wishes.filter(({ id }) => !this.#settled.has(id));
  }

  #newest(topic: string): TopicChange | undefined {
    return this.#open()
      .filter((wish) => wish.topic === topic)
      .at(-1);
  }

  #word(topic: string, kind: TopicChange["kind"]): TopicChange {
    const waiting = this.#disk.changes.filter((wish) => wish.topic === topic).at(-1);
    const isMarked =
      kind === "follow" &&
      (waiting === undefined
        ? this.#follows.has(topic) && !this.#disk.isNew
        : waiting.wasFollowed === true);
    this.#ids += 1;
    return { id: `w${this.#ids}`, topic, kind, ...(isMarked ? { wasFollowed: true } : {}) };
  }

  #wants(topic: string, kind: TopicChange["kind"]): boolean {
    const word = this.#word(topic, kind);
    this.#disk = { ...this.#disk, changes: [...this.#disk.changes, word] };
    this.#wishes = [...this.#wishes, word];
    this.#unproved.delete(topic);
    this.#library.change([word]);
    return true;
  }

  #asks(): boolean {
    const call = this.#library.offers(this.#isOut);
    if (call === undefined) return false;
    this.#library.sends(this.#isOut);
    this.#isOut = true;
    this.#serial += 1;
    this.#tries.push({
      serial: this.#serial,
      call,
      wishes: new Set(this.#open().map(({ id }) => id)),
      isLate: false,
      ...(call.whole && this.#wholeWishes !== undefined ? { wholeWishes: this.#wholeWishes } : {}),
    });
    return true;
  }

  #judges(one: Try | undefined): boolean {
    if (one === undefined) return false;
    one.answer = this.#service.judges(one.call);
    return true;
  }

  #onTheWay(isLate: boolean): readonly Try[] {
    return this.#tries.filter((one) => one.answer !== undefined && one.isLate === isLate);
  }

  #drops(one: Try | undefined): boolean {
    this.#tries = this.#tries.filter((other) => other !== one);
    return one !== undefined;
  }

  #answered(one: Try | undefined): boolean {
    if (one?.answer === undefined) return false;
    this.#drops(one);
    const before = this.#library.answers;
    console.log("      ", callText(one.call), "=>", answerText(one.answer), one.isLate ? "(second)" : "");
    this.#library.answer(one.call, one.answer, this.#saving?.id);
    const isSure = one.serial > this.#doubtful;
    if (one.isLate || !(isSure || this.#library.answers !== before)) return true;
    for (const other of this.#tries) other.isLate = true;
    this.#isOut = false;
    this.#answers += 1;
    if (one.answer === "list_too_large") this.#isTooLarge(one);
    else if (one.answer.status === "no_list") this.#hasNoList(one.call);
    else if (one.answer.status !== "ended") this.#hearsList(one, one.answer, isSure);
    return true;
  }

  #isTooLarge({ call: { add, remove }, wishes }: Try): void {
    if (this.#query === "yes") this.#query = "may";
    const [topic] = add;
    if (topic === undefined || add.length > 1 || remove.length > 0) return;
    this.#settle(topic, wishes);
    this.#due.refused.add(topic);
  }

  #hasNoList({ base, whole }: ListCall): void {
    this.#query = "no";
    this.#heardNumber = undefined;
    this.#start = "yes";
    this.#isPast = false;
    if (whole && this.#lost !== undefined) return;
    this.#lost = { base, ...(base === null ? {} : { topics: this.#known?.topics ?? [] }) };
    this.#question = undefined;
    if (base === null) this.#question = {};
  }

  #hearsList(
    one: Try,
    answer: Extract<SessionListResult, { readonly status: "stored" | "changed" }>,
    isSure: boolean
  ): void {
    const { base, start, whole, saved } = one.call;
    const { list } = answer;
    const heard = this.#heardNumber;
    const reached =
      heard !== undefined &&
      heard.log === list.log_id &&
      heard.seq !== null &&
      (heard.seq < heard.base ? list.list_seq === heard.seq : list.list_seq >= heard.seq);
    this.#query = heard === undefined || reached || answer.status === "changed" ? "no" : "yes";
    if (this.#query === "no") this.#heardNumber = undefined;
    if (answer.status === "stored") {
      if (start) this.#start = isSure ? "no" : "may";
      this.#rights = false;
      this.#isStored = true;
      this.#changedLog = false;
      this.#takesIn(list, { one, answer });
      for (const topic of saved) {
        this.#words.delete(topic);
      }
      return;
    }
    const isOther = base === null || base.log_id !== list.log_id;
    const isLower = !isOther && list.list_seq < base.list_seq;
    const isAddBack = isLower || (isOther && (whole || (start && this.#disk.listWasAsked)));
    if (isAddBack && !(whole && base === null)) this.#question = { list };
    else this.#takesIn(list, { isAddBack });
  }

  #settle(topic: string, sent: ReadonlySet<string>): void {
    for (const wish of this.#open())
      if (wish.topic === topic && sent.has(wish.id)) this.#due.answered.add(wish.id);
    for (const id of this.#due.answered) this.#settled.add(id);
  }

  #takesIn(
    list: SessionList,
    how: {
      readonly one?: Try;
      readonly answer?: Extract<SessionListResult, { readonly status: "stored" }>;
      readonly isAddBack?: boolean;
      readonly isUnknown?: boolean;
    }
  ): void {
    const isOtherLog = this.#known !== undefined && this.#known.log !== list.log_id;
    const due = this.#due;
    const later = new Set(how.answer?.later?.topics);
    const refused = new Set(how.answer?.refused.map(({ topic }) => topic));
    const off = new Set(list.taken_off.get(CLOSED));
    const explained = new Set([...later, ...refused, ...off]);
    due.list = list;
    for (const topic of refused) due.refused.add(topic);
    if (how.one !== undefined) {
      const { call, wishes: sentWishes } = how.one;
      const wishes = call.whole ? (how.one.wholeWishes ?? new Set<string>()) : sentWishes;
      const isRemembered = call.whole && call.base !== null;
      for (const topic of isRemembered ? [] : [...call.add, ...call.remove]) {
        explained.add(topic);
        if (!later.has(topic)) {
          this.#settle(topic, wishes);
          if (call.whole)
            for (const wish of this.#open())
              if (wish.topic === topic && sentWishes.has(wish.id)) this.#due.mayAnswer.add(wish.id);
        }
      }
      for (const topic of isRemembered ? later : [])
        if (this.#newest(topic) === undefined) due.created.add(topic);
      if (call.whole && !isRemembered)
        for (const { id, topic, kind } of this.#open())
          if (kind === "unfollow" && !call.add.includes(topic) && wishes.has(id))
            due.mayAnswer.add(id);
    }
    const before = this.#known?.topics;
    for (const topic of [T, U]) {
      const wish = this.#newest(topic);
      const isBackAgain =
        how.isAddBack === true &&
        wish?.kind === "follow" &&
        !list.topics.includes(topic) &&
        !explained.has(topic) &&
        !this.#restoring.has(topic) &&
        (before?.includes(topic) === true ||
          this.#open().some(
            (one) => one.topic === topic && one.kind === "follow" && one.wasFollowed === true
          ));
      if (isBackAgain && how.isUnknown) {
        due.mayRestore.add(topic);
        due.mayOff.add(offWord(topic, ELSEWHERE));
      } else if (isBackAgain) due.restored.add(topic);
      if (wish !== undefined) {
        if (wish.kind === "unfollow" && list.topics.includes(topic) && !before?.includes(topic))
          due.mayOn.add(topic);
        if (wish.kind === "follow" && !list.topics.includes(topic) && before?.includes(topic))
          due.mayOff.add(offWord(topic, ELSEWHERE));
        continue;
      }
      if (explained.has(topic) || before === undefined) continue;
      if (before.includes(topic) && !list.topics.includes(topic))
        (this.#told.has(topic) ? due.mayOff : due.off).add(offWord(topic, ELSEWHERE));
      if (!before.includes(topic) && list.topics.includes(topic)) due.added.add(topic);
    }
    for (const topic of off) if (!this.#told.has(topic)) due.off.add(offWord(topic, CLOSED));
    for (const topic of this.#words.keys()) if (!off.has(topic)) this.#words.set(topic, "may");
    if (before === undefined)
      for (const topic of [T, U])
        if (
          list.topics.includes(topic) !== this.#follows.has(topic) &&
          this.#newest(topic) === undefined
        )
          this.#unproved.add(topic);
    this.#known = { log: list.log_id, seq: list.list_seq, topics: list.topics };
    if (how.one === undefined && isOtherLog) {
      this.#changedLog = true;
      this.#start = "yes";
    }
    if (
      how.one !== undefined &&
      (this.#first === undefined ||
        this.#first.log !== list.log_id ||
        list.list_seq < this.#first.seq)
    )
      this.#first = { log: list.log_id, seq: list.list_seq };
    this.#lost = undefined;
    this.#nullBase = "no";
  }

  #givesWhole(isKnown: boolean): boolean {
    const question = this.#question;
    if (question === undefined || !this.#library.isHostAsked) return false;
    const wanted = [T, U].filter((topic) => {
      const waiting = this.#newest(topic);
      return waiting === undefined ? this.#follows.has(topic) : waiting.kind === "follow";
    });
    if (isKnown) {
      const words = wanted.map((topic) => this.#newest(topic) ?? this.#word(topic, "follow"));
      const made = words.filter(({ id }) => !this.#wishes.some((wish) => wish.id === id));
      this.#disk = { ...this.#disk, changes: [...made, ...this.#disk.changes] };
      this.#wishes = [...made, ...this.#wishes];
      this.#wholeWishes = new Set(words.map(({ id }) => id));
      this.#library.whole(words);
    } else {
      this.#follows.clear();
      this.#library.whole("not-known");
    }
    this.#question = undefined;
    if (question.list !== undefined)
      this.#takesIn(question.list, { isAddBack: true, isUnknown: !isKnown });
    else if (this.#lost !== undefined) {
      this.#lost.topics = isKnown ? wanted : [];
      this.#due.isGone = !isKnown;
      if (!isKnown && this.#known !== undefined) this.#known = { ...this.#known, topics: [] };
    }
    return true;
  }

  #saves(): boolean {
    const [first] = this.#library.saves;
    if (this.#saving !== undefined || first === undefined) return false;
    this.#saving = first;
    return true;
  }

  #hasNotSaved(): boolean {
    if (this.#saving === undefined) return false;
    this.#library.saveFailed(this.#saving.id);
    this.#saving = undefined;
    return true;
  }

  #hasSaved(): boolean {
    if (this.#saving === undefined) return false;
    const { id, news } = this.#saving;
    const { answered, changes: made = [], list, takenOff, takenOn, refused } = news;
    const back = new Set(takenOn.map(({ topic }) => topic));
    for (const topic of back) this.#restoring.delete(topic);
    const unmarked = ({ wasFollowed, ...wish }: TopicChange): TopicChange =>
      wasFollowed && !back.has(wish.topic) ? { ...wish, wasFollowed } : wish;
    const done = this.#disk.changes.filter((wish) => answered.includes(wish.id));
    this.#disk = {
      ...this.#disk,
      changes: [...made, ...this.#disk.changes]
        .filter((wish) => !answered.includes(wish.id))
        .map(unmarked),
      ...(list === undefined ? {} : { savedList: list, isNew: false }),
      ...(news.listWasAsked ? { listWasAsked: true } : {}),
      ...(news.listAskIsOver ? { listWasAsked: false } : {}),
    };
    this.#wishes = this.#wishes.map(unmarked);
    if (news.followsGone) this.#follows.clear();
    for (const { topic, kind } of done) {
      if (kind === "follow") this.#follows.add(topic);
      else this.#follows.delete(topic);
      this.#unproved.delete(topic);
    }
    for (const { topic, reason } of takenOff) {
      this.#follows.delete(topic);
      if (reason !== ELSEWHERE) this.#words.set(topic, "yes");
    }
    for (const { topic } of [...takenOff, ...refused]) {
      this.#follows.delete(topic);
      this.#unproved.delete(topic);
    }
    for (const { topic } of takenOn) {
      this.#follows.add(topic);
      this.#unproved.delete(topic);
    }
    this.#holding.delete(id);
    this.#saving = undefined;
    if (this.#library.saves.some((entry) => entry.id === id)) this.#library.saved(id);
    return true;
  }

  #beat(): boolean {
    const beat = this.#beats.shift();
    if (beat === undefined) return false;
    const { answers, fence, mail } = beat;
    this.#library.heartbeat(fence, mail);
    if (answers !== this.#answers) return true;
    for (const topic of mail.taken_off.get(CLOSED) ?? [])
      if (!this.#told.has(topic)) this.#due.mayOff.add(offWord(topic, CLOSED));
    if (this.#lost !== undefined) return true;
    const isOther = this.#known !== undefined && mail.log_id !== this.#known.log;
    const isSure = this.#question === undefined;
    if (isOther) this.#isInOtherLog();
    if (mail.replaces_wanted) this.#owesStart();
    if (!isOther && this.#known !== undefined && mail.list_seq !== this.#known.seq) {
      this.#query = isSure ? "yes" : "may";
      this.#heardNumber = { log: mail.log_id, seq: mail.list_seq, base: this.#known.seq };
    }
    return true;
  }

  #hearsOtherLog(): boolean {
    if (
      this.#known === undefined ||
      this.#known.log === this.#service.log ||
      this.#lost !== undefined ||
      this.#start === "yes" ||
      this.#rights
    )
      return false;
    this.#library.signIn("log");
    this.#isInOtherLog();
    return true;
  }

  #isInOtherLog(): void {
    const isSure = this.#start !== "yes" && this.#question === undefined;
    if (this.#nullBase !== "yes") this.#nullBase = isSure ? "yes" : "may";
    this.#owesStart();
  }

  #owesStart(): void {
    if (this.#start !== "yes") this.#start = this.#question === undefined ? "yes" : "may";
    this.#doubtful = this.#serial;
  }

  #hears(): void {
    const due = this.#due;
    const fresh = this.#library.saves.filter(({ id }) => id > this.#seen);
    for (const entry of fresh) console.log("       save", newsText(entry));
    const own = fresh.find(({ news }) => news.list !== undefined);
    const at = own?.news.list?.at;
    if (due.list !== undefined && own === undefined)
      this.#fault("rule 7: a list that was taken in is not given to the host");
    if (due.list === undefined && own !== undefined)
      this.#fault("rule 7: a list is taken in, though it does not count now");
    if (at !== undefined && due.list !== undefined)
      if (at.logId !== due.list.log_id || at.listSeq !== due.list.list_seq)
        this.#fault("rule 7: a list is saved under another number than its own");
    const words = (own === undefined ? fresh : [own]).map(({ news }) => news);
    const on = words.flatMap(({ takenOn }) => takenOn.map(({ topic }) => topic));
    const off = words.flatMap(({ takenOff }) =>
      takenOff.map(({ topic, reason }) => offWord(topic, reason))
    );
    const all = fresh.map(({ news }) => news);
    if (on.some((topic) => this.#restoring.has(topic)))
      this.#fault("rule 10: a restored topic is told twice for one loss");
    const mayOn = [...due.mayOn, ...due.mayRestore];
    this.#compares("rule 10: a restored topic is", on, due.restored, [...due.added, ...mayOn]);
    this.#compares("rule 10: a topic that another added is", on, due.added, [
      ...due.restored,
      ...mayOn,
    ]);
    this.#compares("rule 10: a topic that is gone is", off, due.off, due.mayOff);
    const isHeard = (topic: string): boolean =>
      [...due.answered].some((id) => this.#heardRefused.has(`${topic} ${id}`)) ||
      this.#library.saves.some(
        ({ id, news }) => id <= this.#seen && news.refused.some((one) => one.topic === topic)
      );
    this.#compares(
      "rule 10: a refused topic is",
      all.flatMap((news) => news.refused.map(({ topic }) => topic)),
      new Set([...due.refused].filter((topic) => !isHeard(topic))),
      due.refused
    );
    for (const { id, topic } of this.#open())
      if (due.refused.has(topic)) this.#heardRefused.add(`${topic} ${id}`);
    this.#compares(
      "rule 7: an answered wish is",
      all.flatMap(({ answered }) => answered),
      due.answered,
      [...due.mayAnswer, ...this.#settled]
    );
    this.#compares(
      "rule 7: the wish for a topic that has to wait is",
      all.flatMap(({ changes = [] }) => changes.map(({ topic }) => topic)),
      due.created
    );
    for (const { takenOn, takenOff } of all)
      if (takenOn.some(({ topic }) => takenOff.some((other) => other.topic === topic)))
        this.#fault("rule 10: one save tells a topic as back and as gone");
    for (const { news } of fresh) {
      this.#wishes = [...(news.changes ?? []), ...this.#wishes];
      for (const id of news.answered) this.#settled.add(id);
      for (const { topic, reason } of news.takenOff)
        if (reason !== ELSEWHERE) this.#told.add(topic);
    }
    this.#hearsMarks(fresh);
    if (
      own !== undefined &&
      on.some((topic) => due.restored.has(topic) || due.mayRestore.has(topic))
    )
      this.#holding.set(own.id, "a restored topic");
    for (const topic of on)
      if (due.restored.has(topic) || due.mayRestore.has(topic)) this.#restoring.add(topic);
    this.#seen = Math.max(this.#seen, ...fresh.map(({ id }) => id));
  }

  #compares(
    what: string,
    told: readonly string[],
    must: ReadonlySet<string>,
    may: Iterable<string> = []
  ): void {
    const allowed = new Set([...must, ...may]);
    if ([...must].some((one) => !told.includes(one))) this.#fault(`${what} not told`);
    if (told.some((one) => !allowed.has(one))) this.#fault(`${what} told without a cause`);
    if (new Set(told).size < told.length) this.#fault(`${what} told twice`);
  }

  #hearsMarks(fresh: readonly NewsEntry[]): void {
    for (const { id, news } of fresh) {
      if (news.listWasAsked) {
        this.#holding.set(id, "the mark");
        if (this.#lost === undefined) this.#fault("rule 9: the mark is written without no_list");
      }
      if (news.followsGone) this.#holding.set(id, "the empty list");
      if (news.listAskIsOver && (!this.#isPast || this.#hasGap || this.#lost !== undefined))
        this.#fault("rule 9: the mark is ended before a page is past the gaps");
    }
    if (fresh.some(({ news }) => news.followsGone) !== this.#due.isGone)
      this.#fault("rule 7: the host is told at the wrong time that its follows are gone");
    const ends = this.#library.saves.filter(({ news }) => news.listAskIsOver);
    if (
      this.#lacksMark() &&
      !this.#marksAre("queued") &&
      ends.every(({ id }) => id !== this.#saving?.id)
    )
      this.#fault("rule 9: the mark is not written after no_list");
    if (
      this.#disk.listWasAsked &&
      this.#isPast &&
      !this.#hasGap &&
      this.#lost === undefined &&
      ends.length === 0
    )
      this.#fault("rule 9: the end of the mark is not written");
  }

  #marksAre(where: "saved" | "queued"): boolean {
    let isMarked = this.#disk.listWasAsked;
    for (const { news } of this.#library.saves) {
      if (news.listAskIsOver) isMarked = false;
      if (news.listWasAsked && where === "queued") isMarked = true;
    }
    return isMarked;
  }

  #lacksMark(): boolean {
    return (
      this.#lost !== undefined && !(this.#beganNew && !this.#isStored) && !this.#marksAre("saved")
    );
  }

  #asksHost(): void {
    const isAsked = this.#library.isHostAsked;
    if (this.#question === undefined) {
      if (isAsked) this.#fault("rule 7: the host is asked, though nothing needs its list");
      return;
    }
    if (this.#question.list === undefined && this.#lacksMark()) {
      if (isAsked) this.#fault("rule 9: the host is asked before the mark is saved");
    } else if (!isAsked && this.#holding.size === 0)
      this.#fault("rule 7: the host is not asked for its list");
  }

  #owed(): string | undefined {
    if (this.#lost !== undefined) return "rule 7: the whole list does not go after no_list";
    if (this.#start === "yes") return "rule 7: an owed sign-in does not go";
    if (this.#rights) return "rule 6: no list goes under the new rights";
    if (this.#open().length > 0) return "rule 7: a wish of the host does not go";
    if ([...this.#words.values()].includes("yes")) return 'rule 10: the word "saved" does not go';
    if (this.#query === "yes") return "rule 13: another number in a heartbeat starts no list";
    return undefined;
  }

  #goes(): void {
    const call = this.#library.offers(this.#isOut);
    const isAsking = this.#question !== undefined;
    if (call === undefined) {
      if (isAsking || this.#holding.size > 0 || this.#lacksMark()) return;
      const owed = this.#owed();
      if (owed !== undefined && !this.#tries.some((one) => one.isLate)) this.#fault(owed);
      if (this.#start === "may") this.#start = "no";
      if (this.#query === "may") this.#query = "no";
      if (this.#nullBase === "may") this.#nullBase = "no";
      for (const [topic, word] of this.#words) if (word === "may") this.#words.delete(topic);
      return;
    }
    for (const what of this.#holding.values())
      this.#fault(`rule 7: a list goes before the save of ${what}`);
    if (isAsking) this.#fault("rule 7: a list goes before the host has given its own");
    if (this.#lacksMark()) this.#fault("rule 9: a list goes before the mark is saved");
    if (call.new_session !== (this.#beganNew && !this.#isStored))
      this.#fault("rule 7: new_session is not said until the first stored alone");
    if (this.#lost !== undefined) this.#goesWhole(call, this.#lost);
    else this.#goesInPart(call);
  }

  #goesWhole(call: ListCall, { base, topics = [] }: LostList): void {
    if (!call.whole) {
      this.#fault("rule 7: after no_list something else goes than the list");
      return;
    }
    if (!call.start) this.#fault("rule 13: a whole list goes without start");
    if (call.base?.log_id !== base?.log_id || call.base?.list_seq !== base?.list_seq)
      this.#fault("rule 7: a whole list goes on another base");
    const isWished = (topic: string): boolean =>
      base === null && this.#newest(topic)?.kind === "follow";
    const isEnded = (topic: string): boolean =>
      base === null && this.#newest(topic)?.kind === "unfollow";
    if (topics.some((topic) => !call.add.includes(topic) && !isEnded(topic)))
      this.#fault("rule 7: a whole list lacks a topic");
    if (call.add.some((topic) => !topics.includes(topic) && !isWished(topic)))
      this.#fault("rule 7: a whole list has a topic too many");
  }

  #goesInPart(call: ListCall): void {
    if (call.whole) {
      this.#fault("rule 7: a whole list goes without no_list");
      return;
    }
    const { add, remove, saved, base } = call;
    const hasChange = add.length + remove.length > 0;
    if (this.#rights && hasChange)
      this.#fault("rule 6: a change goes before the list under the new rights");
    if ((this.#start === "yes" || call.start) && hasChange)
      this.#fault("rule 7: a change goes before the sign-in");
    if (this.#start === "yes" && !call.start) this.#fault("rule 7: a sign-in goes without start");
    if (this.#start === "no" && call.start) this.#fault("rule 7: a start goes that nobody owes");
    const last = this.#isOut ? this.#tries.filter(({ isLate }) => !isLate).at(-1)?.call : undefined;
    const isWish = (topic: string, kind: TopicChange["kind"]): boolean =>
      this.#newest(topic)?.kind === kind ||
      (kind === "follow" ? last?.add : last?.remove)?.includes(topic) === true;
    if (add.some((topic) => !isWish(topic, "follow")))
      this.#fault("rule 7: a topic is added that the host does not wish now");
    if (remove.some((topic) => !isWish(topic, "unfollow")))
      this.#fault("rule 7: a topic is ended that the host does not end now");
    if (saved.some((topic) => !this.#words.has(topic)))
      this.#fault('rule 10: "saved" names a topic that the host has not saved');
    const isKnown =
      base !== null && base.log_id === this.#known?.log && base.list_seq === this.#known.seq;
    const isNull = base === null && (this.#known === undefined || this.#nullBase !== "no");
    if (this.#nullBase === "yes" ? !isNull : !isKnown && !isNull)
      this.#fault("rule 7: a list goes on another base than the last list taken in");
    const isOwed = this.#owed() !== undefined || this.#start === "may" || this.#query === "may";
    if (!isOwed && this.#words.size === 0 && !this.#isOut)
      this.#fault("rule 7: a list goes that nobody owes");
  }

  #gives(): void {
    if (
      !this.#canRead() ||
      this.#changedLog ||
      this.#first === undefined ||
      this.#known === undefined
    )
      return;
    const { log, seq } = this.#first;
    const newest = this.#known.log === log && this.#known.seq > seq ? this.#known.seq : seq;
    if (!this.#library.givesLive(log, newest))
      this.#fault("rule 13: a live copy of the present list is not given");
    if (this.#library.givesLive(log, seq - 1n))
      this.#fault("rule 13: a live copy from before the first list is given");
  }
}

const n = (v: unknown): string => String(v);
const callText = (c: any): string => `${c.whole ? "WHOLE" : c.start ? "START" : "LIST"} base=${c.base ? c.base.log_id + "/" + n(c.base.list_seq) : "null"} add=[${c.add}] remove=[${c.remove}] saved=[${c.saved}]`;
const answerText = (a: any): string => typeof a === "string" ? a : a.list ? `${a.status} ${a.list.log_id}/${n(a.list.list_seq)} [${a.list.topics}] off=[${[...a.list.taken_off.values()].flat()}]` : a.status;
const newsText = ({ id, news }: any): string => `#${id}${news.list ? ` list ${news.list.at.logId}/${n(news.list.at.listSeq)}` : ""}${news.listWasAsked ? " MARK" : ""}${news.listAskIsOver ? " MARK-ENDS" : ""}${news.followsGone ? " GONE" : ""} on=[${news.takenOn.map((o: any) => o.topic)}] off=[${news.takenOff.map((o: any) => o.topic + ":" + o.reason)}] answered=[${news.answered}]`;
