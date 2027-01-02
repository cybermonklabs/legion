import type { HeartbeatMail, SessionLiveCopy } from "@legion/contracts/envoy-native";
import { beatSent, heartbeatFacts, regularSent } from "./beats";
import { sentFacts } from "./calls";
import { connectedFacts, disconnectedFacts } from "./connection";
import { deliveryFacts, isOnlyLive, losses, mailMissing, turnsAwayFacts } from "./delivery";
import { claimDemands, demandFaults, owedMail } from "./demands";
import { hearsElsewhere } from "./elsewhere";
import { endAnswered, presenceEnds } from "./ending";
import type { Facts } from "./facts";
import { type Host, nameOf } from "./host";
import { placedFacts, restartFacts, saidIn } from "./host-facts";
import { confirmedBy, type ListStores, listLosses, listsIn } from "./list-loss";
import { liveFacts, liveHeard } from "./live";
import { forgets } from "./mailbox";
import { NOTHING } from "./nothing";
import { mayEndRow, restsFrom } from "./overtaken";
import { neverGiven, putOffDemands } from "./put-off";
import { addsBack, matches } from "./restoration";
import { savedFacts, untold } from "./saved-facts";
import {
  type AskedAt,
  begins,
  hostCall,
  movedBy,
  readsRest,
  silentChangeFaults,
  toldFaults,
  toldReceiptFaults,
} from "./standstill";
import { hostNamed } from "./taking";
import { beatText, textOf } from "./text";
import type { SessionAnswer, SessionItem, SessionNews, SessionRequest } from "./types";
import { heardIn, namedIn, Sides, type Ways } from "./ways";
import { type Frame, liveFrom, readRequest, requestRightsFit, wireFaults } from "./wire";

export interface Copy {
  readonly store: string;
  readonly seq: bigint;
  readonly id: string;
  readonly project: string;
  /** @internal The mode in which the sender wants the message delivered. */
  readonly mode?: string;
}

/** @internal The host's durable words, stored copies and the clock, never the library's state. */
export interface Seen {
  readonly now: number;
  readonly level: number;
  readonly host: Host;
  readonly copies: readonly Copy[];
  readonly store: string;
  readonly last: bigint;
  /** @internal The host has a save of the library that is not done, or the library waits to give it once more. */
  readonly isSaving: boolean;
}

export class Judge extends Sides {
  constructor(
    readonly hostCalls: number,
    ways: Ways = [NOTHING]
  ) {
    super(ways);
  }

  copy(): Judge {
    return new Judge(this.hostCalls, this.ways);
  }

  wire(verb: SessionRequest["verb"] | "heartbeat", frame: Frame, seen: Seen): void {
    for (const fault of wireFaults(verb, frame, seen.level)) this.fail(fault);
    if (verb === "heartbeat") return;
    if (!requestRightsFit(frame, seen.level)) this.fail(`calls: authority (${verb})`);
    if (readRequest(verb, frame.body) === undefined) this.fail(`calls: malformed (${verb})`);
  }

  restored(store: string, seq: bigint): void {
    this.turns((facts) => ({ ...facts, place: { store, seq } }));
  }

  connects(now = 0): void {
    this.turns((facts) => connectedFacts(facts, now));
  }

  disconnects(now: number): void {
    this.turns((facts) => disconnectedFacts(facts, now));
  }

  startsAnew(host: Host, now: number): void {
    this.turns((facts) => restartFacts(facts, host, now));
  }

  newRights(): void {
    this.turns((facts) => ({
      ...facts,
      rights: facts.rights + 1,
      causes: facts.causes + 1,
      trying: new Set(),
    }));
  }

  sent(call: number, request: SessionRequest, text: string, seen: Seen): void {
    this.plays((facts) => sentFacts(facts, call, request, text, seen));
  }

  live(store: string, seq: bigint, id: string | undefined): void {
    if (this.plain.ending === undefined)
      this.turns((facts) => liveHeard(facts, { store, seq, id }));
  }

  /** @internal The first copy of a mailbox after a move says nothing of how far that mailbox goes. */
  liveCopy(live: SessionLiveCopy, own: boolean, seen: Seen, isFirstOfStore = false): void {
    if (this.plain.ending !== undefined) return;
    const log = "log_id" in live.copy ? live.copy.log_id : undefined;
    const hears = (facts: Facts) =>
      liveFacts(facts, live, own, seen, this.hostCalls, isFirstOfStore);
    this.parts((facts) => namedIn(facts, log, hears));
  }

  liveFrame(frame: Frame, seen: Seen): void {
    const live = liveFrom(frame, seen.level);
    if (live === undefined) return;
    const { copy, mailbox_id: store } = live;
    const isFirstOfStore = this.plain.store !== store;
    this.live(store, copy.seq, "message_id" in copy ? copy.message_id : undefined);
    this.liveCopy(live, true, seen, isFirstOfStore);
  }

  beats(beat: number, now: number): void {
    this.turns((facts) => beatSent(facts, beat, now));
  }

  regular(now: number): void {
    this.turns((facts) => regularSent(facts, now));
  }

  /** @internal Once the end has gone out, no answer that still comes is taken in, saved or told, and that of a heartbeat is one. */
  beaten(mail: HeartbeatMail | undefined, beat?: number, now = 0): void {
    const log = mail?.state === "known" ? mail.log_id : undefined;
    const hears = (facts: Facts) => confirmedBy(heartbeatFacts(facts, mail, beat, now), mail);
    this.parts((facts) => (facts.ending?.isOut ? [facts] : namedIn(facts, log, hears)));
  }

  listsIn(stores: ListStores, seen: Seen): void {
    this.turns((facts) => listsIn(facts, stores, seen));
  }

  answered(
    call: number,
    answer: SessionAnswer,
    request: SessionRequest,
    reads: readonly number[],
    seen: Seen
  ): void {
    this.parts((before) => {
      if (before.ending?.isOut) return [endAnswered(before, call, answer, request)];
      const goes = (heard: Facts): Facts => {
        const after = hearsElsewhere(before, heard, call, answer, seen.now);
        const next = forgets(movedBy(before, after, call, answer, seen.now), seen);
        return mayEndRow(before, next, seen);
      };
      const [plain, ...rest] = heardIn(before, call, answer, reads, seen);
      return [goes(plain), ...rest.map(goes)];
    });
  }

  asked(): void {
    this.plays((facts) => {
      const { hasToAsk, mayAsk, slept } = facts;
      const isLost = slept.isLost || slept.after !== undefined;
      return {
        facts: {
          ...facts,
          hasToAsk: false,
          question: "open",
          slept: { ...slept, isLost, after: undefined },
        },
        faults:
          mayAsk || hasToAsk
            ? []
            : ["follows: the host is asked for its whole list, and no list was lost"],
      };
    });
  }

  named(host: Host): void {
    this.turns((facts) => hostNamed(facts, host));
  }

  knowsNone(host: Host): void {
    this.turns((facts) => ({
      ...facts,
      listObservations: facts.listObservations.map((one) => ({ ...one, isUnknown: true })),
    }));
    this.named(host);
  }

  cannotName(): void {
    this.turns((facts) => ({ ...facts, hasToAsk: true, question: "open" }));
  }

  /** @internal `asked` is what the host had asked for when the library handed it this save. */
  saved(news: SessionNews, before: Host, after: Host, asked = after.changes): void {
    this.plays((facts) => savedFacts(facts, news, before, after, asked));
  }

  untold(): readonly string[] {
    return this.least(untold);
  }

  beatText(beat: number): unknown {
    return this.ways.map((facts) => beatText(facts, beat));
  }

  waitsFor(topics: readonly string[], host: Host, now: number, askedAt: AskedAt): void {
    for (const fault of silentChangeFaults(this.plain, topics, host, now, askedAt))
      this.fail(fault);
  }

  /** @internal Whether an answer has called this kind of call malformed. */
  isUnfit(verb: string): boolean {
    return this.ways.some(
      ({ bad, isListMalformed }) =>
        (verb === "list" && isListMalformed) ||
        [...bad.keys()].some((key) => key.split("/")[0] === verb)
    );
  }

  tellsUnfit(verb: string): void {
    if (verb === "list") this.turns((facts) => ({ ...facts, isListMalformed: false }));
  }

  standsStill(since: number, now: number): void {
    if (now - since < 2 * 60_000)
      this.fail("silence: the host hears of a standstill before it has lasted two minutes");
  }

  ends(now: number, until: number, isStop = false): void {
    const ending = { at: now, until, isStop, isOut: false, heard: 0 };
    this.turns((facts) => ({ ...facts, ending }));
  }

  presenceEnds({ host, now }: Seen): void {
    this.plays((facts) => presenceEnds(facts, host, now));
  }

  given(item: SessionItem, seen: Seen): void {
    if (this.plain.ending !== undefined)
      this.fail("end: the host gets something after it has ended the session");
    const name = hostCall(nameOf(item));
    this.plays((before) => {
      const { facts, faults } = deliveryFacts(before, item, seen, this.hostCalls);
      return { facts: { ...facts, stands: begins(before.stands, name, seen.now) }, faults };
    });
  }

  said(name: string, word: "done" | "not-now", isGap: boolean, now: number): void {
    this.parts((facts) => saidIn(facts, name, word, isGap, now));
  }

  turnsAway(id: string, seen: Seen): void {
    this.plays((facts) => turnsAwayFacts(facts, id, seen));
  }

  isOnlyLive(id: string): boolean {
    return isOnlyLive(this.plain, id);
  }

  placed(seq: bigint, level: number, seen: Seen): void {
    this.plays((facts) => placedFacts(facts, seq, level, seen));
  }

  /** @internal With a connection, the host hears of a standstill only for a reason that shows from outside. */
  silent(isSilent: boolean, seen: Seen, isConnected = true): void {
    if (isSilent === this.plain.isSilent)
      this.fail("silence: the host hears twice that its mail stands still, or that it moves again");
    this.plays((facts) => ({
      facts: { ...facts, isSilent },
      faults: isSilent && isConnected ? toldFaults(facts, seen) : [],
    }));
  }

  /** @internal The same for the receipts and the refusals. */
  receiptsSilent(isSilent: boolean, seen: Seen, isConnected = true): void {
    if (isSilent === this.plain.isReceiptSilent)
      this.fail(
        "silence: the host hears twice that its receipts stand still, or that they have an answer again"
      );
    this.plays((facts) => ({
      facts: { ...facts, isReceiptSilent: isSilent },
      faults: isSilent && isConnected ? toldReceiptFaults(facts, seen) : [],
    }));
  }

  losses(seen: Seen): readonly Copy[] {
    return this.least((facts) => losses(facts, seen));
  }

  mailMissing(seen: Seen, gaps: number): readonly string[] {
    return this.least((facts) => [
      ...mailMissing(facts, seen, gaps),
      ...neverGiven(facts, seen),
      ...listLosses(facts, seen),
    ]);
  }
  /** @internal Whether the list of this news is one that the host's own topics are added to again. */
  addsBack(news: SessionNews): boolean {
    return this.ways.some(({ listObservations }) =>
      listObservations.some((one) => matches(news, one) && addsBack(one))
    );
  }

  rests(seen: Seen): void {
    this.plays((before) => {
      const facts = restsFrom(readsRest(forgets(before, seen), seen), seen);
      return {
        facts,
        faults: [
          ...demandFaults(facts, seen),
          ...claimDemands(facts, seen, this.hostCalls),
          ...putOffDemands(facts, seen, this.hostCalls),
        ],
      };
    });
  }

  owed(seen: Seen): readonly string[] {
    return this.least((facts) => owedMail(facts, seen));
  }

  text(
    now: number,
    calls: ReadonlyMap<number, string>,
    matters: (id: string) => boolean,
    isGapOpen: (name: string) => boolean
  ): unknown {
    return this.ways.map((facts) => textOf(facts, now, calls, matters, isGapOpen));
  }
}
