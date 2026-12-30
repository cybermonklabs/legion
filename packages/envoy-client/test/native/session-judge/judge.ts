import type { HeartbeatMail, SessionLiveCopy } from "@legion/contracts/envoy-native";
import { answerFacts } from "./answers";
import { beatSent, heartbeatFacts } from "./beats";
import { sentFacts } from "./calls";
import { deliveryFacts, losses, mailMissing } from "./delivery";
import { demandFaults, owedMail } from "./demands";
import { presenceEnds } from "./ending";
import { type Facts, NONE, NOTHING } from "./facts";
import { type Host, nameOf } from "./host";
import { placedFacts, restartFacts, saidFacts } from "./host-facts";
import { confirmedBy, type ListStores, listLosses, listsIn } from "./list-loss";
import { liveFacts, liveHeard } from "./live";
import { restsFrom } from "./overtaken";
import { putOffDemands } from "./put-off";
import { addsBack, matches } from "./restoration";
import { savedFacts, untold } from "./saved-facts";
import { begins, CONNECTION, hostCall, movedBy, toldFaults } from "./standstill";
import { takesWaiting } from "./taking";
import { beatText, textOf } from "./text";
import type { SessionAnswer, SessionItem, SessionNews, SessionRequest } from "./types";
import { type Frame, liveFrom, readRequest, requestRightsFit, wireFaults } from "./wire";

export interface Copy {
  readonly store: string;
  readonly seq: bigint;
  readonly id: string;
  readonly project: string;
}

/** @internal The host's durable words, stored copies and the clock, never the library's state. */
export interface Seen {
  readonly now: number;
  readonly level: number;
  readonly host: Host;
  readonly copies: readonly Copy[];
  readonly store: string;
  readonly last: bigint;
}

export class Judge {
  readonly faults: string[] = [];
  #facts: Facts;

  constructor(
    readonly hostCalls: number,
    facts: Facts = NOTHING
  ) {
    this.#facts = facts;
  }

  copy(): Judge {
    return new Judge(this.hostCalls, this.#facts);
  }

  get isListed(): boolean {
    return this.#facts.storedList?.rights === this.#facts.rights;
  }

  fail(fault: string): void {
    if (!this.faults.includes(fault)) this.faults.push(fault);
  }

  wire(verb: SessionRequest["verb"] | "heartbeat", frame: Frame, seen: Seen): void {
    for (const fault of wireFaults(verb, frame, seen.level)) this.fail(fault);
    if (verb !== "heartbeat" && !requestRightsFit(frame, seen.level))
      this.fail(`calls: authority (${verb})`);
    if (verb !== "heartbeat" && readRequest(verb, frame.body) === undefined)
      this.fail(`calls: malformed (${verb})`);
  }

  restored(store: string, seq: bigint): void {
    this.#facts = { ...this.#facts, place: { store, seq } };
  }

  connects(now = 0): void {
    const { causes, ending, link } = this.#facts;
    this.#facts = {
      ...this.#facts,
      ending: ending && { ...ending, isOut: ending.isOut || now >= ending.until },
      link: link + 1,
      causes: causes + 1,
      had: NONE,
      receipts: { ...this.#facts.receipts, low: undefined },
      stands: begins(this.#facts.stands, CONNECTION, now),
      open: new Map(),
      beats: new Map(),
      trying: new Set(),
      pageThrough: undefined,
      liveThrough: undefined,
      page: undefined,
      droppedThrough: 0,
      resetReach: this.#facts.copies
        .filter((one) => one.store === this.#facts.store)
        .reduce((last, one) => (one.copy.seq > last ? one.copy.seq : last), this.#facts.resetReach),
    };
  }

  startsAnew(host: Host): void {
    this.#facts = restartFacts(this.#facts, host);
  }

  newRights(): void {
    this.#facts = {
      ...this.#facts,
      rights: this.#facts.rights + 1,
      causes: this.#facts.causes + 1,
      trying: new Set(),
    };
  }

  sent(call: number, request: SessionRequest, text: string, seen: Seen): void {
    const result = sentFacts(this.#facts, call, request, text, seen);
    this.#facts = result.facts;
    for (const fault of result.faults) this.fail(fault);
  }

  live(store: string, seq: bigint, id: string | undefined): void {
    if (this.#facts.ending !== undefined) return;
    this.#facts = liveHeard(this.#facts, store, seq, id);
  }

  /** @internal The first copy of a mailbox after a move says nothing of how far that mailbox goes. */
  liveCopy(live: SessionLiveCopy, own: boolean, seen: Seen, isFirstOfStore = false): void {
    if (this.#facts.ending !== undefined) return;
    this.#facts = liveFacts(this.#facts, live, own, seen, this.hostCalls, isFirstOfStore);
  }

  liveFrame(frame: Frame, seen: Seen): void {
    const live = liveFrom(frame, seen.level);
    if (live === undefined) return;
    const isFirstOfStore = this.#facts.store !== live.mailbox_id;
    this.live(
      live.mailbox_id,
      live.copy.seq,
      "message_id" in live.copy ? live.copy.message_id : undefined
    );
    this.liveCopy(live, true, seen, isFirstOfStore);
  }

  beats(beat: number, now: number): void {
    this.#facts = beatSent(this.#facts, beat, now);
  }

  beaten(mail: HeartbeatMail | undefined, beat?: number, now = 0): void {
    this.#facts = confirmedBy(heartbeatFacts(this.#facts, mail, beat, now), mail);
  }

  listsIn(stores: ListStores, seen: Seen): void {
    this.#facts = listsIn(this.#facts, stores, seen);
  }

  answered(
    call: number,
    answer: SessionAnswer,
    _request: SessionRequest,
    reads: readonly number[],
    seen: Seen
  ): void {
    const after = answerFacts(this.#facts, call, answer, reads, seen);
    this.#facts = movedBy(this.#facts, after, call, answer, seen.now);
  }

  asked(): void {
    const { hasToAsk, mayAsk, slept } = this.#facts;
    if (!mayAsk && !hasToAsk)
      this.fail("follows: the host is asked for its whole list, and no list was lost");
    this.#facts = {
      ...this.#facts,
      hasToAsk: false,
      question: "open",
      slept: { ...slept, isLost: slept.isLost || slept.after !== undefined, after: undefined },
    };
  }

  named(host: Host): void {
    this.#facts = takesWaiting({ ...this.#facts, question: "answered" }, host);
  }

  knowsNone(host: Host): void {
    this.#facts = {
      ...this.#facts,
      listObservations: this.#facts.listObservations.map((one) => ({ ...one, isUnknown: true })),
    };
    this.named(host);
  }

  cannotName(): void {
    this.#facts = { ...this.#facts, hasToAsk: true, question: "open" };
  }

  /** @internal `asked` is what the host had asked for when the library handed it this save. */
  saved(news: SessionNews, before: Host, after: Host, asked = after.changes): void {
    const result = savedFacts(this.#facts, news, before, after, asked);
    this.#facts = result.facts;
    for (const fault of result.faults) this.fail(fault);
  }

  untold(): readonly string[] {
    return untold(this.#facts);
  }

  beatText(beat: number): unknown {
    return beatText(this.#facts, beat);
  }

  waitsFor(topics: readonly string[], { changes }: Host): void {
    const { deferred } = this.#facts;
    if (topics.some((topic) => !deferred.has(topic) && !changes.some((one) => one.topic === topic)))
      this.fail("silence: the host hears that a topic waits, and no change of it is open");
  }

  standsStill(since: number, now: number): void {
    if (now - since < 2 * 60_000)
      this.fail("silence: the host hears of a standstill before it has lasted two minutes");
  }

  ends(now: number, until: number): void {
    this.#facts = { ...this.#facts, ending: { at: now, until, isOut: false } };
  }

  presenceEnds(): void {
    this.#facts = { ...this.#facts, ending: presenceEnds(this.#facts) };
  }

  given(item: SessionItem, seen: Seen): void {
    if (this.#facts.ending !== undefined)
      this.fail("end: the host gets something after it has ended the session");
    const result = deliveryFacts(this.#facts, item, seen, this.hostCalls);
    const stands = begins(this.#facts.stands, hostCall(nameOf(item)), seen.now);
    this.#facts = { ...result.facts, stands };
    for (const fault of result.faults) this.fail(fault);
  }

  said(name: string, word: "done" | "not-now", isGap: boolean, now: number): void {
    this.#facts = saidFacts(this.#facts, name, word, isGap, now);
  }

  placed(seq: bigint, level: number, seen: Seen): void {
    const result = placedFacts(this.#facts, seq, level, seen);
    this.#facts = result.facts;
    for (const fault of result.faults) this.fail(fault);
  }

  /** @internal With a connection, the host hears of a standstill only for a reason that shows from outside. */
  silent(isSilent: boolean, seen: Seen, isConnected = true): void {
    if (isSilent && isConnected)
      for (const fault of toldFaults(this.#facts, seen)) this.fail(fault);
    if (isSilent === this.#facts.isSilent)
      this.fail("silence: the host hears twice that its mail stands still, or that it moves again");
    this.#facts = { ...this.#facts, isSilent };
  }

  losses(seen: Seen): readonly Copy[] {
    return losses(this.#facts, seen);
  }

  mailMissing(seen: Seen, gaps: number): readonly string[] {
    return [...mailMissing(this.#facts, seen, gaps), ...listLosses(this.#facts, seen)];
  }
  /** @internal Whether the list of this news is one that the host's own topics are added to again. */
  addsBack(news: SessionNews): boolean {
    return this.#facts.listObservations.some((one) => matches(news, one) && addsBack(one));
  }

  rests(seen: Seen): void {
    this.#facts = restsFrom(this.#facts, seen);
    const put = putOffDemands(this.#facts, seen, this.hostCalls);
    for (const fault of [...demandFaults(this.#facts, seen), ...put]) this.fail(fault);
  }
  /** @internal A page of a new reading can lead back to a mailbox that was left. */
  standsAt(store: string): boolean {
    return this.#facts.store === store;
  }

  isLiveThrough(seq: bigint): boolean {
    return this.#facts.liveThrough?.seq === seq;
  }

  owed(seen: Seen): readonly string[] {
    return owedMail(this.#facts, seen);
  }

  /** @internal A first read that names no mailbox, answered by another one than the library has heard since: neither is newer. */
  isAmbiguous(call: number, store: string): boolean {
    const { open, store: heard } = this.#facts;
    return open.get(call)?.store === "" && heard !== "" && heard !== store;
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
