import type {
  HeartbeatMail,
  SessionListResult,
  SessionMailPage,
  SessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import type { SessionAnswer, SessionItem, SessionRequest } from "../../../src/native/session";
import type { SessionNews } from "../../../src/native/session-news";
import { type Facts, NONE, NOTHING, PUT_OFF_MS, type Taken, textOf, UNANSWERED_MS } from "./facts";
import { gapName, type Host, nameOf, withOne } from "./host";
import { newestOf, newsFaults } from "./news";
import { SESSION, sees } from "./wire";

const MOST_CALLS_AT_ONCE = 100;
const SILENT_MS = 2 * 60_000;

export interface Copy {
  readonly store: string;
  readonly seq: bigint;
  readonly id: string;
  readonly project: string;
}

/** @internal What anybody can see from outside: what was stored, what the host has, and the clock. */
export interface Seen {
  readonly now: number;
  readonly level: number;
  readonly host: Host;
  readonly copies: readonly Copy[];
  readonly store: string;
  readonly last: bigint;
}

type ListRequest = Extract<SessionRequest, { verb: "list" }>["request"];

const set = <T>(map: ReadonlyMap<string, T>, name: string, value: T): ReadonlyMap<string, T> =>
  new Map(map).set(name, value);

export class Judge {
  readonly faults: string[] = [];
  #facts: Facts;
  #burst = { at: 0, calls: 0 };

  constructor(
    readonly hostCalls: number,
    facts: Facts = NOTHING
  ) {
    this.#facts = facts;
  }

  copy(): Judge {
    return new Judge(this.hostCalls, this.#facts);
  }

  /** @internal Whether a list is stored under the present rights. */
  get isListed(): boolean {
    return this.#facts.listed === this.#facts.rights;
  }

  fail(fault: string): void {
    if (!this.faults.includes(fault)) this.faults.push(fault);
  }

  #know(change: Partial<Facts>): void {
    this.#facts = { ...this.#facts, ...change };
  }

  restored(store: string, seq: bigint): void {
    this.#know({ place: { store, seq } });
  }

  connects(): void {
    const { link, causes } = this.#facts;
    this.#know({ link: link + 1, causes: causes + 1, hasPage: false, had: NONE });
  }

  /** @internal A new program knows of a copy, a gap and a call only what comes from now on. Where the host was asked for its
   * list and that is not over, the first gap after the sign-in has to say so once more. */
  startsAnew({ at, isAsked, topics }: Host): void {
    const { rights, place, passed, progress, causes, newest, listAnswered, link } = this.#facts;
    this.#facts = {
      ...NOTHING,
      ...{ rights, place, passed, progress, causes, newest, listAnswered, link },
      listed: rights - 1,
      slept: { ...NOTHING.slept, isLost: isAsked },
      ownList: at === undefined ? null : { log_id: at.logId, list_seq: at.listSeq, topics },
    };
  }

  newRights(): void {
    const { rights, causes } = this.#facts;
    this.#know({ rights: rights + 1, causes: causes + 1 });
  }

  /** @internal The library knows now that the mailboxes were restored. */
  moves(): void {
    this.#know({ hasPage: false, had: NONE });
  }

  sent(call: number, request: SessionRequest, text: string, seen: Seen): void {
    const { verb } = request;
    const { now } = seen;
    if (verb === "mail") this.#readSent(call, request.request);
    else if (verb === "receipt") this.#receiptSent(request.request, seen);
    else if (verb === "list") this.#listSent(request.request, seen);
    const { sent, causes, progress } = this.#facts;
    this.#know({ newest: call });
    const name =
      verb === "refuse" ? `${verb}/${request.request.mailbox_id}/${request.request.seq}` : verb;
    const last = sent.get(name);
    if (
      last?.text === text &&
      last.causes === causes &&
      last.progress === progress &&
      now - last.at < UNANSWERED_MS
    ) {
      this.fail(`6: the same ${verb} goes again without a pause, a step forward or a cause`);
    }
    this.#burst = { at: now, calls: this.#burst.at === now ? this.#burst.calls + 1 : 1 };
    if (this.#burst.calls > MOST_CALLS_AT_ONCE) this.fail("6: calls go round without a pause");
    this.#know({
      sent: set(sent, name, { request: request.request, text, at: now, causes, progress }),
    });
  }

  #readSent(
    call: number,
    { after, mailbox_id }: Extract<SessionRequest, { verb: "mail" }>["request"]
  ): void {
    const { had, hasPage, listed, rights } = this.#facts;
    const from = after.get(SESSION);
    if (from === undefined) this.#know({ had: { ...NONE, since: call, last: had.last } });
    else if (had.store === mailbox_id && from < had.seq) {
      this.fail("calls: a read names a lower number than the last copy that the library got");
    }
    if (!hasPage && after.size > 0) {
      this.fail("calls: the first read of a connection or a mailbox names a number");
    }
    if (listed !== rights) {
      this.fail("calls: a read goes before the list is stored under the present rights");
    }
  }

  #receiptSent(
    { mailbox_id, places, handled }: Omit<SessionReceiptRequest, "request_id">,
    { copies, host, level }: Seen
  ): void {
    const { heard, settled, taken, place } = this.#facts;
    const to = places.get(SESSION)?.seq ?? 0n;
    const waits = ({ store, seq, id, project }: Copy) =>
      store === mailbox_id &&
      seq <= to &&
      sees(level, project) &&
      heard.get(id)?.store === store &&
      (store !== place.store || seq > place.seq) &&
      host.refused.has(id) &&
      !settled.has(id);
    if (copies.some(waits)) {
      this.fail("4: a receipt passes a refused copy whose refusal has no answer");
    }
    if (handled === null) return;
    if (!host.handled.has(handled.message_id)) {
      this.fail("4: a receipt names a copy as handled that the host did not handle");
    }
    const isHigher = ([id, { log }]: readonly [string, Taken]) =>
      host.handled.has(id) &&
      heard.get(id)?.store === mailbox_id &&
      log?.log_id === handled.log_id &&
      log.log_seq > handled.log_seq;
    if ([...taken].some(isHigher)) {
      this.fail("4: a receipt names another handled copy than the highest");
    }
  }

  live(store: string, seq: bigint, id: string | undefined): void {
    const { causes, heard, link, rights } = this.#facts;
    this.#know({
      causes: causes + 1,
      ...(id === undefined
        ? {}
        : { heard: set(heard, id, { store, seq, link, rights, call: undefined, behind: [] }) }),
    });
  }

  beaten(mail: HeartbeatMail | undefined): void {
    if (mail?.state === "known") this.#know({ causes: this.#facts.causes + 1 });
  }

  answered(
    call: number,
    answer: SessionAnswer,
    request: SessionRequest,
    reads: readonly number[],
    { copies }: Seen
  ): void {
    if (!("result" in answer)) {
      if (answer.refusal.code !== "unavailable") this.#steps();
      return;
    }
    if (request.verb === "list") {
      this.#listed(call, answer.result as SessionListResult, request.request);
    } else if (request.verb === "refuse") {
      const { mailbox_id, seq } = request.request;
      const refused = copies.find((copy) => copy.store === mailbox_id && copy.seq === seq);
      if (refused !== undefined) {
        this.#know({ settled: withOne(this.#facts.settled, refused.id) });
      }
    } else if (request.verb === "mail") this.#page(call, answer.result as SessionMailPage);
    else if (request.verb === "receipt") {
      const { places, mailbox_id } = answer.result as SessionMailPage & {
        places: SessionReceiptRequest["places"];
      };
      this.#confirmed(mailbox_id, places.get(SESSION)?.seq ?? 0n, request.request, reads);
    }
    this.#steps();
  }

  /** @internal A page of a mailbox that the library has left. It is an answer, and nothing in it counts. */
  outdated(): void {
    this.#steps();
  }

  #listSent(request: ListRequest, { host }: Seen): void {
    const isSaved =
      !("base" in request) ||
      request.base === null ||
      (host.at?.logId === request.base.log_id && host.at.listSeq === request.base.list_seq);
    const { ownList, slept } = this.#facts;
    const waits = newestOf(host.changes);
    const isAddedBack = host.topics.some(
      (topic) => waits.get(topic) === "follow" && !ownList?.topics.includes(topic)
    );
    if (slept.isLost && "whole" in request && !request.whole && !isSaved && isAddedBack) {
      this.fail(
        "follows: a topic is added back, and the sign-in goes out before the host saved it"
      );
    }
    if (this.#facts.slept.isLost && "start" in request && !request.start) {
      this.fail("follows: a list was lost, and a change goes out before the sign-in");
    }
    if ("whole" in request && request.whole && !request.new_session && !host.isAsked) {
      this.fail(
        "follows: a whole list goes out before the host has saved that it was asked for it"
      );
    }
  }

  #listed(call: number, result: SessionListResult, request: ListRequest): void {
    const { had, listAnswered, newest, ownList, refusedTopics, rights, slept } = this.#facts;
    if (call < listAnswered) return;
    const isNoList = result.status === "no_list";
    const list = "list" in result ? result.list : null;
    const base = "base" in request ? request.base : null;
    const own = ownList !== null && ownList.log_id === list?.log_id ? ownList : base;
    const isLower =
      result.status === "changed" &&
      own !== null &&
      (own.log_id !== result.list.log_id || own.list_seq > result.list.list_seq);
    this.#know({ listAnswered: call, mayAsk: isLower || isNoList, ownList: list ?? ownList });
    if (isNoList) this.#lost();
    if (isNoList || isLower) this.#know({ had: { ...had, since: newest + 1 } });
    if (result.status !== "stored") return;
    const refused = new Set([...refusedTopics, ...result.refused.map(({ topic }) => topic)]);
    this.#know({ listed: rights, refusedTopics: refused });
    if (!slept.isLost) return;
    const after = "new_session" in request && request.new_session ? undefined : newest;
    this.#know({ slept: { isLost: false, after, gaps: new Map() } });
  }

  /** @internal The library asks the host for its whole list, so it takes the list for lost. */
  asked(): void {
    const { hasToAsk, mayAsk } = this.#facts;
    if (!mayAsk && !hasToAsk) {
      this.fail("follows: the host is asked for its whole list, and no list was lost");
    }
    this.#know({ hasToAsk: false });
    this.#lost();
  }

  cannotName(): void {
    this.#know({ hasToAsk: true });
  }

  #lost(): void {
    const { slept } = this.#facts;
    this.#know({ slept: { ...slept, isLost: true, after: undefined } });
  }

  saved(news: SessionNews, before: Host, after: Host): void {
    const { refusedTopics, slept } = this.#facts;
    for (const fault of newsFaults(before, news, after)) this.fail(fault);
    if (news.refused.some(({ topic }) => !refusedTopics.has(topic))) {
      this.fail("follows: the host hears of a refusal that the service did not say");
    }
    const isGapOwed =
      slept.gaps.size > 0 && ![...slept.gaps.keys()].some((name) => after.gaps.has(name));
    if (news.listAskIsOver && (slept.isLost || slept.after !== undefined || isGapOwed)) {
      this.fail("follows: the ask for the list is over before a page without a gap has shown it");
    }
  }

  waitsFor(topics: readonly string[], { changes }: Host): void {
    if (topics.some((topic) => !changes.some((change) => change.topic === topic))) {
      this.fail("silence: the host hears that a topic waits, and no change of it is open");
    }
  }

  standsStill(since: number, now: number): void {
    if (now - since < SILENT_MS) {
      this.fail("silence: the host hears of a standstill before it has lasted two minutes");
    }
  }

  #steps(): void {
    this.#know({ progress: this.#facts.progress + 1 });
  }

  #page(call: number, page: SessionMailPage): void {
    const { link, rights } = this.#facts;
    const heard = new Map(this.#facts.heard);
    const taken = new Map(this.#facts.taken);
    const store = page.mailbox_id;
    const behind = page.gaps.map(gapName);
    for (const { message_id: id, seq } of page.copies) {
      heard.set(id, { store, seq, link, rights, call, behind: taken.has(id) ? [] : behind });
      const known = taken.get(id);
      if (known !== undefined && known.confirmed === undefined && known.store !== store) {
        taken.set(id, { ...known, store, seq });
      }
    }
    this.#know({ heard, taken, hasPage: true });
    const { broughtGaps, gaps, had, slept } = this.#facts;
    this.#know({ broughtGaps: new Set([...broughtGaps, ...behind]) });
    if (slept.after !== undefined && call > slept.after && call >= had.last) {
      const isNews = (name: string) =>
        !gaps.has(name) || gaps.get(name)?.reads.includes(call) === false;
      const words = behind
        .filter(isNews)
        .map((name) => [name, broughtGaps.has(name) ? "may" : "has to"] as const);
      this.#know({ slept: { ...slept, after: undefined, gaps: new Map(words) } });
    }
    if (call < had.since || call < had.last) return;
    this.#know({ had: { ...had, last: call } });
    this.#gets(store, page.through.get(SESSION)?.seq ?? 0n);
  }

  #gets(store: string, seq: bigint): void {
    const { had } = this.#facts;
    if (had.store !== store || seq > had.seq) this.#know({ had: { ...had, store, seq } });
  }

  #confirmed(
    store: string,
    place: bigint,
    { gaps }: Pick<SessionReceiptRequest, "gaps">,
    reads: readonly number[]
  ): void {
    const taken = new Map(this.#facts.taken);
    for (const [id, known] of taken) {
      if (known.confirmed !== undefined || known.store !== store || known.seq > place) continue;
      taken.set(id, { ...known, confirmed: { reads } });
    }
    const saved = new Map(this.#facts.gaps);
    for (const gap of gaps) if (saved.has(gapName(gap))) saved.set(gapName(gap), { reads });
    const confirmed = new Set(gaps.map(gapName));
    const broughtGaps = [...this.#facts.broughtGaps].filter((name) => !confirmed.has(name));
    this.#know({ taken, gaps: saved, broughtGaps: new Set(broughtGaps) });
  }

  given(item: SessionItem, { now, level, host, copies }: Seen): void {
    const name = nameOf(item);
    const facts = this.#facts;
    if (host.open.length >= this.hostCalls) {
      this.fail(`limits: more than ${this.hostCalls} calls are open at the host`);
    }
    if (host.open.some((open) => open.name === name)) {
      this.fail("3: what the host has open is given to it once more");
    }
    const putOff = facts.putOff.get(name);
    if (putOff !== undefined && now - putOff < PUT_OFF_MS) {
      this.fail("2: what the host put off comes again before 5 seconds are over");
    }
    const waiting = new Map(facts.putOff);
    waiting.delete(name);
    this.#know({ putOff: waiting });
    if (item.kind === "gap") {
      this.#gapGiven(name, item.followsSlept === true, host);
      if (!facts.gaps.has(name)) return;
      const confirmed = facts.gaps.get(name);
      if (confirmed === undefined) this.fail("3: a gap that the host has saved is told again");
      return;
    }
    const hearing = facts.heard.get(name);
    if (hearing === undefined) {
      this.fail("7: the host gets a copy that never came");
      return;
    }
    if (hearing.rights !== facts.rights) {
      this.fail("7: the host gets a copy that came under other rights than the present ones");
    } else if (hearing.link !== facts.link) {
      this.fail("7: the host gets a copy that came on an earlier connection");
    }
    const known = facts.taken.get(name);
    if (known !== undefined && host.refused.has(name)) {
      this.fail("3: a refused copy is given again");
    }
    if (known !== undefined && host.handled.has(name)) {
      const reads = known.confirmed?.reads;
      if (reads === undefined) {
        this.fail("3: a handled copy above the place is given again");
      } else if (hearing.call !== undefined && reads.includes(hearing.call)) {
        this.fail("3: a confirmed copy is given again from an older page");
      }
    }
    const at = item.kind === "message" ? item.mail.seq : hearing.seq;
    if (hearing.call === undefined && at === hearing.seq) this.#gets(hearing.store, at);
    if (known === undefined || !host.handled.has(name)) {
      const log = item.kind === "message" ? item.mail : undefined;
      this.#know({ taken: set(facts.taken, name, { store: hearing.store, seq: at, log }) });
    }
    const isLeft = ({ id, store, seq, project }: Copy) =>
      id !== name &&
      store === hearing.store &&
      seq < at &&
      sees(level, project) &&
      !this.#isDone(id, host);
    if (copies.some((copy) => isLeft(copy) && !host.open.some((open) => open.name === copy.id))) {
      this.fail("2: the host gets a copy before an older one that it has not handled");
    }
    if (
      hearing.behind.some(
        (gap) => !facts.gaps.has(gap) && !host.open.some((open) => open.name === gap)
      )
    ) {
      this.fail("2: the host gets a copy before the gap of its page");
    }
  }

  #gapGiven(name: string, saysSlept: boolean, host: Host): void {
    const { slept } = this.#facts;
    if (saysSlept && !slept.gaps.has(name)) {
      this.fail("follows: a gap says that they slept, and is not of the first page after the list");
    }
    if (saysSlept && !host.isAsked && ![...slept.gaps.values()].includes("told")) {
      this.fail("follows: a gap says that they slept, and the host was not asked for its list");
    }
    if (!saysSlept && slept.gaps.get(name) === "has to") {
      this.fail(
        "follows: the gap of the first page after a lost list does not say that they slept"
      );
    }
    if (!saysSlept) return;
    const gaps = [...slept.gaps.keys()].map((gap) => [gap, gap === name ? "told" : "may"] as const);
    this.#know({ slept: { ...slept, gaps: new Map(gaps) } });
  }

  #isDone(id: string, host: Host): boolean {
    return host.handled.has(id) || host.refused.has(id) || this.#facts.passed.has(id);
  }

  said(name: string, word: "done" | "not-now", isGap: boolean, now: number): void {
    const { putOff, gaps, progress } = this.#facts;
    if (word === "not-now") {
      this.#know({ putOff: set(putOff, name, now) });
      return;
    }
    this.#know({
      progress: progress + 1,
      ...(isGap && !gaps.has(name) ? { gaps: set(gaps, name, undefined) } : {}),
    });
  }

  placed(seq: bigint, level: number, { host, copies, store }: Seen): void {
    const { place } = this.#facts;
    if (place.store === store && place.seq === seq) return;
    if (place.store === store && seq < place.seq) this.fail("4: the place goes back");
    for (const copy of copies) {
      if (copy.store !== store || copy.seq > seq || copy.seq <= place.seq) continue;
      if (!sees(level, copy.project)) this.#know({ passed: withOne(this.#facts.passed, copy.id) });
      else if (!this.#isDone(copy.id, host)) {
        this.fail("4: the place passes a copy that is neither handled nor refused");
      }
    }
    this.#know({ place: { store, seq } });
  }

  silent(isSilent: boolean): void {
    if (isSilent === this.#facts.isSilent) {
      this.fail("silence: the host hears twice that its mail stands still, or that it moves again");
    }
    this.#know({ isSilent });
  }

  /** @internal The messages that a restore took from the session, as long as the host has saved no gap that says so. */
  losses({ level, host, copies, store }: Seen): readonly Copy[] {
    if ([...host.gaps].some((gap) => gap.includes(`/${store}/`))) return [];
    const stands = new Set(copies.filter((copy) => copy.store === store).map(({ id }) => id));
    return copies.filter(
      ({ id, project }) => !stands.has(id) && sees(level, project) && !this.#isDone(id, host)
    );
  }

  /** @internal What is still missing of statement 1 and of the place, once all faults but one are healed. */
  mailMissing(seen: Seen, gaps: number): readonly string[] {
    const { level, host, copies, store, last } = seen;
    const { place } = this.#facts;
    const missing: string[] = [];
    const isOwed = ({ id, project }: Copy) => sees(level, project) && !this.#isDone(id, host);
    if (copies.some((copy) => copy.store === store && isOwed(copy))) {
      missing.push("1: a message that the session may see never comes to its end");
    }
    if (this.losses(seen).length > 0) {
      missing.push("1: a message is gone, and the host has saved no gap that says so");
    }
    if (gaps > 0) missing.push("1: a gap is never confirmed");
    if (
      [...this.#facts.slept.gaps].some(([name, word]) => word === "has to" && host.gaps.has(name))
    ) {
      missing.push(
        "follows: the host saves the gap after a lost list, and never hears that they slept"
      );
    }
    if (place.seq !== last) missing.push("way out: the place does not reach the end");
    if (this.#facts.isSilent)
      missing.push("silence: the host never hears that its mail moves again");
    return missing;
  }

  text(
    now: number,
    calls: ReadonlyMap<number, string>,
    matters: (id: string) => boolean,
    isGapOpen: (name: string) => boolean
  ): unknown {
    return textOf(this.#facts, now, calls, matters, isGapOpen);
  }
}
