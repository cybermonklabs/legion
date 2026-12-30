import type {
  SessionCopyId,
  SessionMailCopy,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import type { HeldCopies } from "./mailbox-order-held";
import { gapName } from "./mailbox-order-service";
import type { Gate } from "./mailbox-order-statements";

const OPEN_MAX = 2;
const PUT_OFF_MS = 5_000;

export interface Held {
  readonly store: string;
  readonly copy: SessionMailCopy;
}

export type Refused = Pick<SessionCopyId, "message_id" | "seq">;

export type Refusals = ReadonlyMap<
  string,
  { readonly store: string; readonly spot: SessionPlace }
>;

export interface Item {
  readonly key: string;
  readonly what: Held | { readonly gap: SessionMailPageGap };
  isOld: boolean;
  at: "waiting" | "open" | "put off";
  until: number;
}

export class MailboxHost {
  readonly refused = new Set<string>();
  readonly refusals = new Map<string, { readonly store: string; readonly spot: SessionPlace }>();
  isSlow = false;
  saving?: SessionMailPageGap;
  watch?: HeldCopies;
  readonly #sent = new Map<string, number>();
  #row: Item[] = [];
  readonly #again = new Map<string, number>();

  get opens(): readonly Item[] {
    return this.#row.filter(({ at }) => at === "open");
  }

  get held(): readonly Held[] {
    return this.#row.flatMap(({ what }) => ("copy" in what ? [what] : []));
  }

  get hasGap(): boolean {
    return this.saving !== undefined || this.#row.some(({ what }) => "gap" in what);
  }

  get hasRefusalToSend(): boolean {
    return [...this.refusals.keys()].some((id) => !this.#sent.has(id));
  }

  get sentRefusal():
    | { readonly id: string; readonly store: string; readonly sentAt: number }
    | undefined {
    for (const [id, { store }] of this.refusals) {
      const sentAt = this.#sent.get(id);
      if (sentAt !== undefined) return { id, store, sentAt };
    }
    return undefined;
  }

  keeps(isSameStore: boolean): ReadonlySet<string> {
    const kept = this.#row.filter(({ at, what }) => isSameStore || at === "open" || "gap" in what);
    const keys = new Set(kept.map(({ key }) => key));
    if (this.saving !== undefined) keys.add(gapName(this.saving));
    if (isSameStore) for (const id of this.refusals.keys()) keys.add(id);
    return keys;
  }

  sendsRefusal(now: number): boolean {
    const id = [...this.refusals.keys()].find((one) => !this.#sent.has(one));
    if (id !== undefined) this.#sent.set(id, now);
    return id !== undefined;
  }

  losesRefusals(): boolean {
    const isSent = this.#sent.size > 0;
    this.#sent.clear();
    return isSent;
  }

  answersRefusal(id: string): void {
    this.refusals.delete(id);
    this.#sent.delete(id);
  }

  endsRefusals(): readonly { readonly store: string; readonly copy: Refused }[] {
    const ended = [...this.refusals].map(([id, { store, spot }]) => {
      return { store, copy: { message_id: id, seq: spot.seq } };
    });
    this.refusals.clear();
    this.#sent.clear();
    return ended;
  }

  slows(): boolean {
    const isNew = !this.isSlow;
    this.isSlow = true;
    return isNew;
  }

  has(key: string): boolean {
    const isSaving = this.saving !== undefined && gapName(this.saving) === key;
    return isSaving || this.#row.some((item) => item.key === key);
  }

  gate(now: number): Gate {
    return {
      now,
      isFree: this.opens.length < OPEN_MAX,
      hasWaiting: this.#row.some(({ at }) => at !== "open"),
    };
  }

  takes(
    gaps: readonly SessionMailPageGap[],
    copies: readonly SessionMailCopy[],
    store: string,
    now: number
  ): void {
    const next = this.#row.findIndex(({ at }) => at !== "open");
    const fresh = gaps.map((gap) => this.#item(gapName(gap), { gap }));
    this.#row.splice(next === -1 ? this.#row.length : next, 0, ...fresh);
    for (const copy of copies) {
      if (this.refused.has(copy.message_id)) {
        this.#refuses(copy, store);
        continue;
      }
      const item = this.#item(copy.message_id, { store, copy });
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
      if (item.at === "put off" && now < item.until) break;
      if (item.at === "open") continue;
      isMoved ||= item.at === "put off";
      item.at = "waiting";
      if (this.opens.length >= OPEN_MAX) break;
      item.at = "open";
      this.watch?.opens(item.key);
      isMoved = true;
    }
    return isMoved;
  }

  ends(item: Item): void {
    this.#row = this.#row.filter((other) => other !== item);
  }

  putsOff(item: Item, now: number): number {
    item.at = "put off";
    item.until = now + PUT_OFF_MS;
    this.#again.set(item.key, item.until);
    this.watch?.putsOff(item.key, item.until);
    return item.until;
  }

  refusesAgain(
    copies: readonly SessionCopyId[],
    store: string,
    isComplete: (id: string) => boolean
  ): readonly SessionCopyId[] {
    const again = copies.filter(
      ({ message_id: id }) => this.refused.has(id) && !this.refusals.has(id) && !isComplete(id)
    );
    for (const copy of again) this.#refuses(copy, store);
    return again;
  }

  drops(): readonly Held[] {
    const isKept = ({ at, what }: Item): boolean => at === "open" || "gap" in what;
    const dropped = this.#row.filter((item) => !isKept(item));
    this.#row = this.#row.filter(isKept);
    for (const item of this.opens) item.isOld = true;
    return dropped.flatMap(({ what }) => ("copy" in what ? [what] : []));
  }

  #item(key: string, what: Item["what"]): Item {
    const until = this.#again.get(key);
    const at = until === undefined ? "waiting" : "put off";
    return { key, what, isOld: false, at, until: until ?? 0 };
  }

  #refuses(copy: SessionCopyId, store: string): void {
    this.refusals.set(copy.message_id, { store, spot: copy });
    this.#sent.delete(copy.message_id);
  }
}
