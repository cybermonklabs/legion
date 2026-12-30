import type {
  SessionCopyId,
  SessionMailCopy,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import type { Unfinished } from "../../src/native/mailbox";
import { gapName } from "./mailbox-order-service";
import type { Gate } from "./mailbox-order-statements";

const OPEN_MAX = 2;
const PUT_OFF_MS = 5_000;

/** A copy with the mailbox in which its number counts. */
export interface Held {
  readonly store: string;
  readonly copy: SessionMailCopy;
}

export type Refused = Pick<SessionCopyId, "message_id" | "seq">;

/** What the host gets in its turn: a copy, or a gap that it can only save. */
export interface Item {
  readonly key: string;
  readonly what: Held | { readonly gap: SessionMailPageGap };
  isOld: boolean;
  at: "waiting" | "open" | "put off";
}

/** The row of what waits for the host and what it has, and the refusals without an answer. */
export class MailboxHost {
  readonly refused = new Set<string>();
  readonly refusals = new Map<string, Unfinished>();
  isSlow = false;
  #row: Item[] = [];
  #again = 0;

  get opens(): readonly Item[] {
    return this.#row.filter(({ at }) => at === "open");
  }

  get held(): readonly Held[] {
    return this.#row.flatMap(({ what }) => ("copy" in what ? [what] : []));
  }

  keeps(isSameStore: boolean): ReadonlySet<string> {
    if (!isSameStore) return new Set(this.opens.map(({ key }) => key));
    return new Set([...this.#row.map(({ key }) => key), ...this.refusals.keys()]);
  }

  endsRefusals(): readonly { readonly store: string; readonly copy: Refused }[] {
    const ended = [...this.refusals].map(([id, { store, spot }]) => {
      return { store, copy: { message_id: id, seq: spot.seq } };
    });
    this.refusals.clear();
    return ended;
  }

  get hasGap(): boolean {
    return this.#row.some(({ what }) => "gap" in what);
  }

  slows(): boolean {
    const isNew = !this.isSlow;
    this.isSlow = true;
    return isNew;
  }

  has(key: string): boolean {
    return this.#row.some((item) => item.key === key);
  }

  gate(now: number): Gate {
    const isFree = this.opens.length < OPEN_MAX;
    return { now, isFree, hasWaiting: this.#row.some(({ at }) => at !== "open") };
  }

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
      if (this.refused.has(copy.message_id)) {
        this.refusals.set(copy.message_id, { store, spot: copy });
        continue;
      }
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

  putsOff(item: Item, now: number): number {
    item.at = "put off";
    this.#again = now + PUT_OFF_MS;
    return this.#again;
  }

  refusesAgain(
    copies: readonly SessionCopyId[],
    store: string,
    isComplete: (id: string) => boolean
  ): readonly SessionCopyId[] {
    const again = copies.filter(
      ({ message_id: id }) => this.refused.has(id) && !this.refusals.has(id) && !isComplete(id)
    );
    for (const copy of again) this.refusals.set(copy.message_id, { store, spot: copy });
    return again;
  }

  drops(): readonly Held[] {
    const isKept = ({ at, what }: Item): boolean => at === "open" || "gap" in what;
    const dropped = this.#row.filter((item) => !isKept(item));
    this.#row = this.#row.filter(isKept);
    for (const item of this.opens) item.isOld = true;
    return dropped.flatMap(({ what }) => ("copy" in what ? [what] : []));
  }
}
