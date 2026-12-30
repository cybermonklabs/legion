import { type Beat, MailboxBeats } from "./mailbox-order-beats";
import { MailboxMail } from "./mailbox-order-mail";
import { gapName } from "./mailbox-order-service";

const TURNS_MAX = 8_000;
const DAY_MS = 24 * 60 * 60_000;

export class MailboxOrder extends MailboxMail {
  readonly #beats = new MailboxBeats();

  receiptCountsAsLost(): boolean {
    return this.receipts.countsAsLost();
  }

  override breaks(): boolean {
    this.#beats.drops();
    return super.breaks();
  }

  changesRights(): boolean {
    this.isConnected = false;
    this.list.newRights();
    return this.breaks();
  }

  connects(): boolean {
    const isNew = !this.isConnected;
    this.isConnected = true;
    return isNew;
  }

  losesList(): boolean {
    if (!this.isConnected) return false;
    this.library.recovers();
    this.judge.recovers();
    this.list.isDue = true;
    return this.ends();
  }

  storesList(how: "own" | "own with a gap" | "another's"): boolean {
    const hasGap = how === "own with a gap";
    if (!this.isConnected || !this.list.isDue) return false;
    if (hasGap && this.host.saving !== undefined) return false;
    this.service.storesList();
    if (how === "another's") return true;
    this.list.stores({ log_id: this.service.log, list_seq: this.service.list });
    if (hasGap) {
      const gap = this.service.notesGap();
      this.host.saving = gap;
      this.judge.gives(gapName(gap));
    }
    return true;
  }

  savesListGap(): boolean {
    const { saving } = this.host;
    if (saving === undefined) return false;
    this.host.saving = undefined;
    this.library.saves(saving);
    this.judge.saves(gapName(saving));
    return this.ends();
  }

  beatGoes(): boolean {
    return this.isConnected && this.#beats.goes(this.now, this.receipts.answered);
  }

  beatIsJudged(): boolean {
    return this.#beats.reaches(this.service);
  }

  beatIsAnswered(which: 0 | -1): boolean {
    const beat = this.#beats.answers(which);
    return beat !== undefined && this.#hears(beat);
  }

  beats(): boolean {
    if (!this.isConnected) return false;
    const { store, last, log, gaps } = this.service;
    const receipts = this.receipts.answered;
    return this.#hears({ sentAt: Infinity, receipts, store, last, log, hasGaps: gaps.length > 0 });
  }

  heals(): void {
    this.live = [];
    this.connects();
    for (let phase = 0; phase < 3 && this.faults.length === 0; phase += 1) {
      const { place, store } = this.service;
      const { reached } = this.judge.reading;
      const isPassed = phase < 2 && this.judge.store === store && reached > place;
      const since = isPassed ? reached : place;
      if (phase === 1) this.beats();
      if (phase === 2) this.breaks();
      let turns = 0;
      while (turns < TURNS_MAX && this.faults.length === 0 && this.#settles()) turns += 1;
      this.judge.settles(phase, this.service, since, turns < TURNS_MAX);
    }
  }

  #settles(): boolean {
    const isHostReady = !this.host.isSlow;
    if (this.storesList("own") || this.savesListGap()) return true;
    if (isHostReady && this.says("handled", 0)) return true;
    this.judges("whole");
    this.receiptReaches(false);
    if (this.answers(0) || this.receiptIsAnswered()) return true;
    this.passes(DAY_MS);
    if (isHostReady && this.host.opens.length > 0) return true;
    const isReceiptOut = this.sendsReceipt();
    if (this.asks() || isReceiptOut) return true;
    if (this.refusalIsAnswered() || this.refusalGoes()) return true;
    return !isHostReady && this.says("handled", 0);
  }

  #hears({ sentAt, receipts, store, last, log, hasGaps }: Beat): boolean {
    this.moves(store, sentAt);
    this.list.hearsLog(log);
    this.library.heard(store, last);
    this.judge.beats(store, last);
    const isKnown = this.host.hasGap || this.library.savedGaps.length > 0;
    this.isGapDue ||= hasGaps && !isKnown && receipts === this.receipts.answered;
    return this.ends();
  }
}
