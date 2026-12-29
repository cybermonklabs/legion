import type { HeartbeatMail, SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import * as follows from "../../src/native/follows";
import { takeAnswer, wholeList } from "../../src/native/list-answer";
import { isNext, newMailbox } from "../../src/native/mailbox";
import type { NewsEntry, SessionNews, TopicChange } from "../../src/native/session-news";

const TOPICS = ["notifications.dispatch.t", "notifications.dispatch.u", "notifications.dispatch.v"];

type SavedList = NonNullable<SessionNews["list"]>;
type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;
interface Disk {
  changes: TopicChange[];
  savedList?: SavedList;
  listWasAsked: boolean;
  isNew: boolean;
}
interface Library {
  start(disk: Disk): void;
  next(now: number): follows.ListCall | undefined;
  retry(): void;
  answer(call: follows.ListCall, answer: SessionListResult | "list_too_large", now: number, saving: number | undefined): void;
  whole(words: readonly TopicChange[] | "not-known"): void;
  change(words: readonly TopicChange[]): void;
  saved(id: number): void;
  failed(id: number): void;
  signIn(reason: "rights" | "log" | "start"): void;
  reconnect(): void;
  heartbeat(after: number, mail: KnownMail): void;
  pastGaps(): void;
  endAsk(): void;
  isHostAsked(): boolean;
  liveIsEligible(log: string, listSeq: bigint): string;
  readonly saves: readonly NewsEntry[];
  readonly answerCount: number;
}
interface Request {
  readonly call: follows.ListCall;
  readonly serial: number;
  readonly group: number;
  readonly rights: number;
  readonly wishes: readonly TopicChange[];
  readonly hostSupplied: boolean;
  answer?: SessionListResult | "list_too_large";
}
interface Adoption {
  readonly key: string;
  readonly list: SessionList;
  readonly restored: Set<string>;
  readonly removed: Map<string, string>;
  readonly addBack: boolean;
  readonly answered: Set<string>;
}

export const EVENTS = [
  "the host follows t",
  "the host follows u",
  "the host ends t",
  "the host ends u",
  "the list is asked",
  "the list times out",
  "the first list is judged",
  "the last list is judged",
  "the first list is answered",
  "the last list is answered",
  "a second answer to the same request arrives",
  "the first answer is lost",
  "the save starts",
  "the save succeeds",
  "the save fails",
  "the host answers its whole list",
  "the host does not know its list",
  "another program follows t",
  "another program ends t",
  "another program follows u",
  "another program stores an empty list",
  "the service takes t off",
  "the service loses its list",
  "the log returns under a new identity",
  "the log goes back under its own identity",
  "the records return from backup",
  "a heartbeat goes out",
  "the first heartbeat answers",
  "the last heartbeat answers",
  "the rights change",
  "the connection breaks",
  "the program restarts",
  "the host loses its comparison list",
  "the first normal page is past gaps",
  "the page gaps are saved",
  "time passes",
] as const;
export type Event = (typeof EVENTS)[number];

export const ONWARD: readonly Event[] = [
  "the list is asked",
  "the first list is judged",
  "the first list is answered",
  "the last list is judged",
  "the last list is answered",
  "the save starts",
  "the save succeeds",
  "the host answers its whole list",
];

function key(list: SessionList): string {
  return `${list.log_id}/${list.list_seq}`;
}

const library = (disk: Disk): Library => {
  let state = follows.newFollows(disk);
  return {
    start(saved: Disk): void { state = follows.newFollows(saved); },
    next(now: number): follows.ListCall | undefined {
      const next = follows.startList(state, now);
      if (next === undefined) return undefined;
      state = next.state;
      return next.call;
    },
    retry(): void { state = follows.retryList(state); },
    answer(call: follows.ListCall, answer: SessionListResult | "list_too_large", now: number, saving: number | undefined): void {
      state = takeAnswer(state, call, answer, now, () => 0);
    },
    whole(words: readonly TopicChange[] | "not-known"): void { state = wholeList(state, words); },
    change(words: readonly TopicChange[]): void { state = follows.change(state, words); },
    saved(id: number): void { state = follows.saveNews(state, id); },
    failed(id: number): void { state = follows.askEndFailed(state, id); },
    signIn(reason: "rights" | "log" | "start"): void { state = follows.signIn(state, reason); },
    reconnect(): void { state = follows.reconnect(state); },
    heartbeat(after: number, mail: KnownMail): void { state = follows.heartbeat(state, after, mail); },
    pastGaps(): void { state = follows.pastGaps(state); },
    endAsk(): void { state = follows.endAsk(state); },
    liveIsEligible(log: string, listSeq: bigint): string {
      const mailbox = { ...newMailbox("s"), store: "m1", reading: "stands" as const, number: { seq: 0n, log_seq: 0n, log_id: log } };
      return isNext(mailbox, { mailbox_id: "m1", copy: {
        session: "s", seq: 1n, log_seq: 1n, log_id: log, before: 0n, list_seq: listSeq,
        kind: "message", message_id: "live", first_at: 0, publication_digest: "", publisher: "",
        mention_dedupe_keys: new Map(), origin_subject: "", origin_project: "", body: "",
      } }, { firstList: state.firstList, isOwn: true, isFree: true, isKnown: false, hasWaiting: false }).kind;
    },
    isHostAsked(): boolean { return state.whole === "wanted"; },
    get saves(): readonly NewsEntry[] { return state.news; },
    get answerCount(): number { return state.listAnswers; },
  };
};

export class ListOrder {
  readonly faults: string[] = [];
  readonly trace: string[] = [];
  #disk: Disk;
  #client: Library;
  #service: SessionList | undefined;
  #log = "l1";
  #logCount = 1;
  #last = 2_000_010n;
  #rights = 0;
  #rightsOwed = true;
  #startOwed = true;
  #everStored = false;
  #now = 0;
  #ids = 0;
  #serial = 0;
  #accepted = 0;
  #group = 0;
  #retryGroup: number | undefined;
  #settledGroups = new Set<number>();
  #requests: Request[] = [];
  #delivered: Request[] = [];
  #active = false;
  #saving: NewsEntry | undefined;
  #beats: { readonly after: number; readonly mail: KnownMail }[] = [];
  #wants = new Set([TOPICS[0] as string]);
  #followed = new Set([TOPICS[0] as string]);
  #told = new Map<string, string>();
  #adoptions: Adoption[] = [];
  #queued = new Set<number>();
  #noticeKeys = new Set<string>();
  #savedNotices = new Set<string>();
  #losses = new Map<string, number>();
  #noticeGate = new Set<string>();
  #noList = false;
  #callbackOwed = false;
  #callbackDone = false;
  #pendingAdoption: Adoption | undefined;
  #queryOwed = false;
  #knownLog = "l1";
  #knownSeq = 2_000_010n;
  #replacesWanted = false;
  #pageEligible = false;
  #pagePast = false;
  #completionAllowed = false;

  constructor() {
    this.#service = this.#list([...this.#wants]);
    this.#disk = {
      changes: [],
      savedList: { topics: [...this.#wants], leavesOut: [], at: { logId: this.#log, listSeq: this.#last } },
      listWasAsked: false,
      isNew: false,
    };
    this.#client = library(this.#disk);
  }

  play(event: Event): boolean {
    this.#now += 1;
    const played = this.#play(event);
    if (played) {
      this.trace.push(event);
      this.#observe();
    }
    return played;
  }

  heals(): void {
    this.#settles();
    this.#checkEnd("without another word");
    this.#beat();
    this.#answerBeat(0);
    this.#settles();
    this.#checkEnd("after a heartbeat");
    this.#break();
    this.#settles();
    this.#checkEnd("after a new connection");
  }

  #play(event: Event): boolean {
    const t = TOPICS[0] as string;
    const u = TOPICS[1] as string;
    switch (event) {
      case "the host follows t": return this.#wish(t, "follow");
      case "the host follows u": return this.#wish(u, "follow");
      case "the host ends t": return this.#wish(t, "unfollow");
      case "the host ends u": return this.#wish(u, "unfollow");
      case "the list is asked": return this.#ask();
      case "the list times out":
        if (!this.#active) return false;
        this.#active = false;
        this.#retryGroup = this.#requests.at(-1)?.group;
        this.#client.retry();
        return true;
      case "the first list is judged": return this.#judge(false);
      case "the last list is judged": return this.#judge(true);
      case "the first list is answered": return this.#answer(false);
      case "the last list is answered": return this.#answer(true);
      case "a second answer to the same request arrives": {
        const previous = this.#delivered.at(-1);
        if (previous === undefined) return false;
        this.#client.answer(previous.call, previous.answer as SessionListResult, this.#now, this.#saving?.id);
        return true;
      }
      case "the first answer is lost": {
        const one = this.#requests.find((one) => one.answer !== undefined);
        if (one === undefined) return false;
        this.#requests = this.#requests.filter((request) => request !== one);
        return true;
      }
      case "the save starts": return this.#startSave();
      case "the save succeeds": return this.#save();
      case "the save fails":
        if (this.#saving === undefined) return false;
        this.#client.failed(this.#saving.id);
        this.#saving = undefined;
        return true;
      case "the host answers its whole list": return this.#whole(false);
      case "the host does not know its list": return this.#whole(true);
      case "another program follows t": return this.#other(t, true);
      case "another program ends t": return this.#other(t, false);
      case "another program follows u": return this.#other(u, true);
      case "another program stores an empty list": return this.#other(undefined, false);
      case "the service takes t off": return this.#takeOff(t);
      case "the service loses its list":
        this.#lose([]);
        this.#service = undefined;
        return true;
      case "the log returns under a new identity": {
        const topics = this.#service?.topics ?? [];
        this.#log = `l${++this.#logCount}`;
        this.#last = 8n;
        this.#service = this.#service === undefined ? undefined : this.#list(topics);
        return true;
      }
      case "the log goes back under its own identity":
        if (this.#last < 11n) return false;
        this.#lose([]);
        this.#last = 9n;
        this.#service = this.#list([]);
        return true;
      case "the records return from backup": this.#replacesWanted = true; return true;
      case "a heartbeat goes out": return this.#beat();
      case "the first heartbeat answers": return this.#answerBeat(0);
      case "the last heartbeat answers": return this.#answerBeat(this.#beats.length - 1);
      case "the rights change":
        this.#rights += 1;
        this.#rightsOwed = true;
        this.#requests = [];
        this.#active = false;
        this.#client.signIn("rights");
        return true;
      case "the connection breaks": return this.#break();
      case "the program restarts": return this.#restart();
      case "the host loses its comparison list":
        if (this.#disk.savedList === undefined) return false;
        delete this.#disk.savedList;
        return this.#restart();
      case "the first normal page is past gaps":
        if (!this.#pageEligible) return false;
        this.#pagePast = true;
        this.#client.pastGaps();
        return true;
      case "the page gaps are saved":
        if (!this.#pagePast) return false;
        this.#completionAllowed = true;
        this.#client.endAsk();
        return true;
      case "time passes": this.#now += 2_000_000; return true;
    }
  }

  #fault(message: string): void {
    if (!this.faults.includes(message)) this.faults.push(message);
  }

  #list(topics: readonly string[], takenOff: ReadonlyMap<string, readonly string[]> = new Map()): SessionList {
    return { log_id: this.#log, list_seq: this.#last, list_id: `list-${this.#log}-${this.#last}`, topics: [...topics], leaves_out: [], taken_off: new Map(takenOff), left_out: 0n };
  }

  #lose(topics: readonly string[]): void {
    for (const topic of this.#service?.topics ?? []) {
      if (!topics.includes(topic)) this.#losses.set(topic, (this.#losses.get(topic) ?? 0) + 1);
    }
  }

  #wish(topic: string, kind: TopicChange["kind"]): boolean {
    const previous = this.#disk.changes.filter((one) => one.topic === topic).at(-1);
    const marked = previous === undefined ? this.#followed.has(topic) : previous.wasFollowed === true;
    const word: TopicChange = { id: `wish-${++this.#ids}`, topic, kind, ...(kind === "follow" && marked ? { wasFollowed: true } : {}) };
    if (kind === "follow") this.#wants.add(topic);
    else this.#wants.delete(topic);
    this.#told.delete(topic);
    this.#disk.changes.push(word);
    this.#client.change([word]);
    return true;
  }

  #ask(): boolean {
    if (this.#active) return false;
    const call = this.#client.next(this.#now);
    if (call === undefined) return false;
    if (call.whole && !this.#noList) this.#fault("rule 7: a whole list goes without no_list");
    if (call.whole && !call.start) this.#fault("rule 7: a whole list has no start");
    if ((this.#startOwed || this.#rightsOwed) && !call.whole && (call.add.length > 0 || call.remove.length > 0))
      this.#fault("rule 6: topic changes go before the owed rights-only list");
    if (this.#noticeGate.size > 0)
      this.#fault("rule 7: recovery goes before its restored-topic notice save");
    if (this.#everStored && call.new_session) this.#fault("rule 7: new_session returns after stored");
    if (call.whole && !this.#disk.listWasAsked && !this.#disk.isNew)
      this.#fault("rule 9: a whole list goes before the mark is saved");
    const group = this.#retryGroup ?? ++this.#group;
    this.#retryGroup = undefined;
    this.#requests.push({ call, group, serial: ++this.#serial, rights: this.#rights, wishes: [...this.#disk.changes], hostSupplied: call.whole && this.#callbackDone });
    this.#active = true;
    return true;
  }

  #judge(last: boolean): boolean {
    const pending = this.#requests.filter((one) => one.answer === undefined);
    const request = last ? pending.at(-1) : pending[0];
    if (request === undefined) return false;
    const { call } = request;
    const base = call.base?.log_id === this.#log && call.base.list_seq <= this.#last + 1_000_000n ? call.base : null;
    const noList = this.#service === undefined || (base !== null && base.list_seq > this.#service.list_seq);
    if (noList && !call.whole) request.answer = { status: "no_list" };
    else if (!noList && (call.whole || base === null || base.list_seq !== this.#service?.list_seq))
      request.answer = { status: "changed", list: this.#service as SessionList, context_id: "rights" };
    else {
      const topics = new Set(call.whole ? call.add : this.#service?.topics ?? []);
      for (const topic of call.add) topics.add(topic);
      for (const topic of call.remove) topics.delete(topic);
      const takenOff = new Map(this.#service?.taken_off);
      for (const [reason, names] of takenOff) takenOff.set(reason, names.filter((topic) => ![...call.saved, ...call.add, ...call.remove].includes(topic)));
      this.#lose([...topics]);
      this.#last = (base !== null && base.list_seq > this.#last ? base.list_seq : this.#last) + 1n;
      this.#service = this.#list([...topics], takenOff);
      if (call.start) this.#replacesWanted = false;
      request.answer = { status: "stored", list: this.#service, added: [], refused: [] };
    }
    return true;
  }

  #answer(last: boolean): boolean {
    const available = this.#requests.filter((one) => one.answer !== undefined);
    const request = last ? available.at(-1) : available[0];
    if (request?.answer === undefined) return false;
    const { call, answer, serial } = request; console.log("ANSWER", serial, call, answer);
    this.#requests = this.#requests.filter((one) => one !== request);
    const eligible = serial > this.#accepted && !this.#settledGroups.has(request.group);
    if (eligible) {
      this.#accepted = serial;
      this.#settledGroups.add(request.group);
      this.#active = false;
      this.#retryGroup = undefined;
      if (answer !== "list_too_large" && answer.status === "no_list") {
        this.#noList = true;
        this.#startOwed = true;
        this.#callbackOwed ||= call.base === null;
        this.#callbackDone = false;
        this.#pageEligible = false;
        this.#pagePast = false;
        this.#completionAllowed = false;
      } else if (answer !== "list_too_large" && (answer.status === "stored" || answer.status === "changed")) {
        const lower = call.base !== null && call.base.log_id === answer.list.log_id && answer.list.list_seq < call.base.list_seq;
        const otherLog = call.base !== null && call.base.log_id !== answer.list.log_id;
        const addBack = answer.status === "changed" && (lower || ((call.whole || (call.start && this.#disk.listWasAsked)) && (call.base === null || otherLog)));
        const needsHost = answer.status === "changed" && !request.hostSupplied && (lower || (addBack && otherLog) || (call.start && this.#disk.listWasAsked && call.base === null));
        if (needsHost) { this.#callbackOwed = true; this.#callbackDone = false; }
        const answered = new Set<string>();
        if (answer.status === "stored" && !call.whole) {
          for (const word of request.wishes) {
            if ((word.kind === "follow" ? call.add : call.remove).includes(word.topic)) answered.add(word.id);
          }
        }
        const removed = new Map<string, string>();
        for (const [reason, topics] of answer.list.taken_off) for (const topic of topics) removed.set(topic, reason);
        const baseline = this.#disk.savedList?.topics ?? [];
        const restored = new Set<string>();
        if (addBack) {
          for (const topic of this.#wants) {
            if (!answer.list.topics.includes(topic) && !removed.has(topic) && (baseline.includes(topic) || this.#disk.changes.some((word) => word.topic === topic && word.kind === "follow" && word.wasFollowed)) && !this.#savedNotices.has(this.#noticeKey(topic, "changed_elsewhere", answer.list))) restored.add(topic);
          }
        }
        const adoption: Adoption = { key: key(answer.list), list: answer.list, restored, removed, answered, addBack };
        if (this.#callbackOwed && !this.#callbackDone) this.#pendingAdoption = adoption;
        else this.#adoptions.push(adoption);
        for (const topic of restored) this.#noticeGate.add(topic);
        if (!needsHost) {
          this.#knownLog = answer.list.log_id;
          this.#knownSeq = answer.list.list_seq;
        }
        if (answer.status === "stored") {
          this.#everStored = true;
          this.#followed = new Set([...this.#followed, ...answer.list.topics.filter((topic) => this.#wants.has(topic))]);
          if (request.rights === this.#rights) this.#rightsOwed = false;
          if (call.start) { this.#startOwed = false; this.#noList = false; this.#pageEligible = true; }
          this.#queryOwed = false;
        } else this.#queryOwed = false;
      }
    }
    this.#delivered.push(request);
    this.#client.answer(call, answer, this.#now, this.#saving?.id);
    return true;
  }

  #whole(unknown: boolean): boolean {
    if (!this.#client.isHostAsked()) return false; console.log("HOST", unknown);
    if (!this.#callbackOwed) this.#fault("rule 7: the host is asked without a recovery reason");
    if (this.#noList && !this.#disk.listWasAsked && !this.#disk.isNew)
      this.#fault("rule 9: the host is asked before the mark is saved");
    this.#callbackOwed = false;
    this.#callbackDone = true;
    if (this.#pendingAdoption !== undefined) {
      const adoption = this.#pendingAdoption;
      adoption.restored.clear();
      if (!unknown && adoption.addBack) {
        for (const topic of this.#wants) {
          if (!adoption.list.topics.includes(topic) && !adoption.removed.has(topic) && (this.#disk.savedList?.topics.includes(topic) || this.#followed.has(topic))) adoption.restored.add(topic);
        }
      }
      this.#noticeGate = new Set(adoption.restored);
      this.#adoptions.push(adoption);
      this.#knownLog = adoption.list.log_id;
      this.#knownSeq = adoption.list.list_seq;
      this.#pendingAdoption = undefined;
    }
    if (unknown) this.#client.whole("not-known");
    else {
      for (const topic of this.#wants) {
        if (!this.#disk.changes.some((word) => word.topic === topic)) {
          this.#disk.changes.push({ id: `wish-${++this.#ids}`, topic, kind: "follow", ...(this.#followed.has(topic) ? { wasFollowed: true } : {}) });
        }
      }
      const words = [...this.#wants].flatMap((topic) => {
        const word = this.#disk.changes.filter((word) => word.topic === topic).at(-1);
        return word?.kind === "follow" ? [word] : [];
      });
      this.#client.whole(words);
    }
    return true;
  }

  #observe(): void {
    if (this.#client.isHostAsked() && this.#noList && !this.#disk.listWasAsked && !this.#disk.isNew)
      this.#fault("rule 9: the host is asked before the mark is saved");
    for (const entry of this.#client.saves) {
      if (this.#queued.has(entry.id)) continue;
      this.#queued.add(entry.id);
      const { news } = entry; console.log("NEWS", news);
      if (news.listWasAsked && !this.#noList) this.#fault("rule 9: the mark is written without no_list");
      if (news.listAskIsOver && !this.#completionAllowed) this.#fault("rule 9: completion is written before an eligible page");
      for (const on of news.takenOn) {
        if (news.takenOff.some((off) => off.topic === on.topic)) this.#fault("rule 10: a topic is both restored and taken off in one save");
        const notice = this.#noticeKey(on.topic, on.reason, news.list);
        if (this.#noticeKeys.has(notice)) this.#fault("rule 10: a restoration is queued twice for one loss");
        this.#noticeKeys.add(notice);
      }
      if (news.list !== undefined) {
        const listKey = `${news.list.at.logId}/${news.list.at.listSeq}`;
        const adoption = this.#adoptions.findLast((one) => one.key === listKey);
        if (adoption !== undefined) {
          for (const topic of adoption.restored) {
            if (!news.takenOn.some((on) => on.topic === topic && on.reason === "changed_elsewhere")) this.#fault("rule 10: a restored topic has no notice beside its adopted list");
          }
          for (const [topic, reason] of adoption.removed) {
            const known = this.#told.get(topic) === reason || this.#client.saves.some((other) => other.id < entry.id && other.news.takenOff.some((off) => off.topic === topic && off.reason === reason));
            if (!known && !news.takenOff.some((off) => off.topic === topic && off.reason === reason)) this.#fault("rule 10: the service removal reason is lost");
            if (news.takenOn.some((on) => on.topic === topic)) this.#fault("rule 10: service removal also has a restoration notice");
          }
        }
      }
    }
  }

  #startSave(): boolean {
    if (this.#saving !== undefined || this.#client.saves[0] === undefined) return false;
    this.#saving = this.#client.saves[0];
    return true;
  }

  #save(): boolean {
    const entry = this.#saving;
    if (entry === undefined) return false;
    const { news } = entry;
    const answered = new Set(news.answered);
    this.#disk.changes = [...(news.changes ?? []), ...this.#disk.changes].filter((word) => !answered.has(word.id)).map(({ wasFollowed, ...word }) => wasFollowed && !news.takenOn.some((on) => on.topic === word.topic) ? { ...word, wasFollowed } : word);
    if (news.list !== undefined) { this.#disk.savedList = news.list; this.#disk.isNew = false; }
    if (news.listWasAsked) this.#disk.listWasAsked = true;
    if (news.listAskIsOver) this.#disk.listWasAsked = false;
    if (news.followsGone) { this.#wants.clear(); this.#followed.clear(); }
    for (const off of [...news.takenOff, ...news.refused]) {
      this.#told.set(off.topic, off.reason);
      this.#followed.delete(off.topic);
      if (off.reason !== "changed_elsewhere") this.#wants.delete(off.topic);
    }
    for (const on of news.takenOn) {
      const notice = this.#noticeKey(on.topic, on.reason, news.list);
      if (this.#savedNotices.has(notice)) this.#fault("rule 10: a restoration is saved twice for one loss");
      this.#savedNotices.add(notice);
      this.#noticeGate.delete(on.topic);
    }
    for (const topic of news.list?.topics ?? []) this.#followed.add(topic);
    this.#client.saved(entry.id);
    this.#saving = undefined;
    return true;
  }

  #noticeKey(topic: string, reason: string, list?: SessionList | SavedList): string {
    if (list?.topics.includes(topic)) {
      const at = "at" in list ? `${list.at.logId}/${list.at.listSeq}` : key(list);
      return `${topic}/${at}/${reason}`;
    }
    return `${topic}/${this.#losses.get(topic) ?? 0}/${reason}`;
  }

  #other(topic: string | undefined, add: boolean): boolean {
    const topics = new Set(topic === undefined ? [] : this.#service?.topics ?? []);
    if (topic !== undefined) { if (add) topics.add(topic); else topics.delete(topic); }
    this.#lose([...topics]);
    this.#last += 1n;
    this.#service = this.#list([...topics]);
    return true;
  }

  #takeOff(topic: string): boolean {
    if (!this.#service?.topics.includes(topic)) return false;
    const topics = this.#service.topics.filter((one) => one !== topic);
    this.#lose(topics);
    this.#last += 1n;
    this.#service = this.#list(topics, new Map([["private_project", [topic]]]));
    return true;
  }

  #beat(): boolean {
    this.#beats.push({ after: this.#client.answerCount, mail: { state: "known", mailbox_id: "m1", log_id: this.#log, list_seq: this.#service?.list_seq ?? null, list_read: true, newest: new Map([["s", 0n]]), taken_off: this.#service?.taken_off ?? new Map(), gaps: false, given_again: false, replaces_wanted: this.#replacesWanted } });
    return true;
  }

  #answerBeat(index: number): boolean {
    const one = this.#beats[index];
    if (one === undefined) return false;
    this.#beats.splice(index, 1);
    if (one.after === this.#client.answerCount && !this.#startOwed && !this.#noList) {
      this.#queryOwed = one.mail.log_id !== this.#knownLog || one.mail.list_seq !== this.#knownSeq;
      if (one.mail.replaces_wanted || one.mail.log_id !== this.#knownLog) this.#startOwed = true;
    }
    this.#client.heartbeat(one.after, one.mail);
    return true;
  }

  #break(): boolean {
    this.#requests = [];
    this.#beats = [];
    this.#active = false;
    this.#delivered = [];
    this.#client.reconnect();
    return true;
  }

  #restart(): boolean {
    this.#requests = [];
    this.#beats = [];
    this.#saving = undefined;
    this.#active = false;
    this.#queued.clear();
    this.#noticeKeys = new Set(this.#savedNotices);
    this.#noticeGate.clear();
    this.#adoptions = [];
    this.#pendingAdoption = undefined;
    this.#callbackOwed = this.#disk.listWasAsked && this.#disk.savedList === undefined;
    this.#callbackDone = false;
    this.#noList = this.#disk.listWasAsked;
    this.#startOwed = true;
    this.#rightsOwed = true;
    this.#pageEligible = false;
    this.#pagePast = false;
    this.#completionAllowed = false;
    this.#delivered = [];
    this.#client.start(this.#disk);
    return true;
  }

  #settles(): void {
    for (let turn = 0; turn < 100; turn += 1) {
      this.#now += 2_000_000;
      const moved = this.#judge(false) || this.#answer(false) || this.#whole(false) || this.#ask() || this.#startSave() || this.#save() || this.#timeout() || this.#finishPage();
      this.#observe();
      if (!moved) return;
    }
    this.#fault("rule 7: list recovery never comes to rest");
  }

  #timeout(): boolean {
    if (!this.#active) return false;
    this.#active = false;
    this.#retryGroup = this.#requests.at(-1)?.group;
    this.#client.retry();
    return true;
  }

  #finishPage(): boolean {
    if (!this.#pageEligible || this.#completionAllowed) return false;
    this.#pagePast = true;
    this.#completionAllowed = true;
    this.#client.pastGaps();
    this.#client.endAsk();
    return true;
  }

  #checkEnd(when: string): void {
    if (this.#startOwed || this.#rightsOwed) this.#fault(`rule 7: the owed sign-in never goes ${when}`);
    if (this.#callbackOwed) this.#fault(`rule 7: the host is never asked ${when}`);
    if (this.#disk.changes.length > 0) this.#fault(`rule 7: a host wish never gets its saved answer ${when}`);
    for (const topic of this.#wants) {
      if (!this.#service?.topics.includes(topic) && !this.#told.has(topic) && this.#disk.savedList?.topics.includes(topic) && (when !== "without another word" || this.#queryOwed || this.#noList || this.#callbackDone)) this.#fault(`rule 7: a wanted topic is lost ${when}`);
    }
    if (!this.#startOwed && !this.#rightsOwed && this.#client.liveIsEligible(this.#knownLog, this.#knownSeq) !== "give") this.#fault("rule 13: a signed-in program has no usable first-list threshold");
  }
}
