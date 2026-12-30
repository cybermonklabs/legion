import type {
  SessionMailCopy,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import {
  handled,
  isSafe,
  type Mailbox,
  place,
  standingPlace,
  type Unfinished,
} from "../../src/native/mailbox";
import type { Gate, MailboxJudge } from "./mailbox-order-judge";
import { gapName, isNewer, type MailService, type Receipt } from "./mailbox-order-service";

const OPEN_MAX = 2;
const PUT_OFF_MS = 5_000;

/** A copy with the mailbox in which its number counts. */
export interface Held {
  readonly store: string;
  readonly copy: SessionMailCopy;
}

/** What the host gets in its turn: a copy, or a gap that it can only save. */
export interface Item {
  readonly key: string;
  readonly what: Held | { readonly gap: SessionMailPageGap };
  isOld: boolean;
  at: "waiting" | "open" | "put off";
}

/** The one normal receipt call of a program, and what its service has answered. */
export class MailboxReceipts {
  told: Receipt["handled"] = null;
  #open?: { readonly sent: Receipt; readonly answer?: SessionPlace | { readonly other: string } };

  asks(
    mailbox: Mailbox,
    host: MailboxHost,
    judge: MailboxJudge,
    [log, newestLog]: readonly [string, string]
  ): boolean {
    const { store, savedGaps: gaps } = mailbox;
    if (this.#open !== undefined || store === undefined) return false;
    const last = handled(mailbox);
    const fresh = last !== null && isNewer(last, this.told, log) ? last : null;
    const isDue = place(mailbox) !== undefined || fresh !== null || gaps.length > 0;
    if (!isDue || !judge.hasRead) {
      judge.receipt(undefined, [log, newestLog], true);
      return false;
    }
    const spot = standingPlace(mailbox);
    const sent: Receipt = { store, handled: fresh, gaps, ...(spot === undefined ? {} : { spot }) };
    const held = host.held.map(({ store: at, copy }) => ({ store: at, spot: copy }));
    judge.receipt(sent, [log, newestLog], isSafe(mailbox, held, host.refusals, spot));
    this.#open = { sent };
    return true;
  }

  reaches(service: MailService, heldBack: boolean): boolean {
    if (this.#open === undefined || this.#open.answer !== undefined) return false;
    const { sent } = this.#open;
    const answer = service.receives(sent, heldBack) ?? { other: service.store };
    this.#open = { sent, answer };
    return true;
  }

  answers() {
    const { sent, answer } = this.#open ?? {};
    if (sent === undefined || answer === undefined) return undefined;
    this.#open = undefined;
    return { sent, answer };
  }

  loses(): boolean {
    const isOpen = this.#open !== undefined;
    this.#open = undefined;
    return isOpen;
  }
}
/** The row of what waits for the host and what it has, and the refusals without an answer. */
export class MailboxHost {
  readonly refused = new Set<string>();
  readonly refusals = new Map<string, Unfinished>();
  #row: Item[] = [];
  #again = 0;

  get opens(): readonly Item[] {
    return this.#row.filter(({ at }) => at === "open");
  }

  get held(): readonly Held[] {
    return this.#row.flatMap(({ what }) => ("copy" in what ? [what] : []));
  }

  get hasGap(): boolean {
    return this.#row.some(({ what }) => "gap" in what);
  }

  has(key: string): boolean {
    return this.#row.some((item) => item.key === key);
  }

  gate(now: number): Gate {
    const isFree = this.opens.length < OPEN_MAX;
    return { now, isFree, hasWaiting: this.#row.some(({ at }) => at !== "open") };
  }

  /** The gaps of a page come before its copies, and a copy before those stored after it. */
  takes(
    {
      gaps,
      copies,
    }: {
      readonly gaps: readonly SessionMailPageGap[];
      readonly copies: readonly SessionMailCopy[];
    },
    store: string,
    now: number
  ): void {
    const next = this.#row.findIndex(({ at }) => at !== "open");
    const fresh = gaps.map((gap): Item => {
      return { key: gapName(gap), what: { gap }, isOld: false, at: "waiting" };
    });
    this.#row.splice(next === -1 ? this.#row.length : next, 0, ...fresh);
    for (const copy of copies) {
      const item: Item = {
        key: copy.message_id,
        what: { store, copy },
        isOld: false,
        at: "waiting",
      };
      const later = this.#row.findIndex(
        ({ what }) => "copy" in what && what.store === store && what.copy.seq > copy.seq
      );
      this.#row.splice(later === -1 ? this.#row.length : later, 0, item);
    }
    this.gives(now);
  }

  /** What was put off comes again after its pause, and what lies behind it waits as long. */
  gives(now: number): boolean {
    let isMoved = false;
    for (const item of this.#row) {
      if (item.at === "put off" && now < this.#again) break;
      if (item.at === "open") continue;
      isMoved ||= item.at === "put off";
      item.at = "waiting";
      if (this.opens.length >= OPEN_MAX) break;
      item.at = "open";
      isMoved = true;
    }
    return isMoved;
  }

  ends(item: Item): void {
    this.#row = this.#row.filter((other) => other !== item);
  }

  /** Until when no read goes for it, if it has to be read again. */
  putsOff(item: Item, now: number): number {
    item.at = "put off";
    this.#again = now + PUT_OFF_MS;
    return this.#again;
  }

  /** Copies that are not open go, and the open ones are from before now on. Gaps stay. */
  drops(): readonly Held[] {
    const isKept = ({ at, what }: Item): boolean => at === "open" || "gap" in what;
    const dropped = this.#row.filter((item) => !isKept(item));
    this.#row = this.#row.filter(isKept);
    for (const item of this.opens) item.isOld = true;
    return dropped.flatMap(({ what }) => ("copy" in what ? [what] : []));
  }
}
