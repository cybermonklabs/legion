import type {
  SessionGapId,
  SessionHandled,
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
  SessionMailRequest,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { hexId } from "./hex-id";
import { copyOf, type Kind } from "./mailbox-order-copies";

export const SESSION = "s";

const PAGE_MAX = 2;
const WAIT_MS = 3_000;
const WAIT_LONG_MS = 30 * 24 * 60 * 60_000;

interface Stored {
  readonly spot: SessionPlace;
  readonly copy?: SessionMailCopy;
  isHidden: boolean;
}

interface Box {
  readonly store: string;
  readonly stored: Stored[];
  readonly before: { readonly place: bigint; readonly gaps: readonly SessionMailPageGap[] }[];
  place: bigint;
}

interface Log {
  readonly name: string;
  readonly places: Map<string, bigint>;
  seq: bigint;
  list: bigint;
}

export interface Receipt {
  readonly store: string;
  readonly spot?: SessionPlace;
  readonly handled: SessionHandled | null;
  readonly gaps: readonly SessionGapId[];
}

export type How =
  | "whole"
  | "waits before a copy"
  | "waits long before a copy"
  | "behind"
  | "says more in vain";

export function isNewer(next: SessionHandled, old: SessionHandled | null, log: string): boolean {
  if (old === null) return true;
  return next.log_id === old.log_id ? next.log_seq > old.log_seq : next.log_id === log;
}

export class MailService {
  handled: SessionHandled | null = null;
  gaps: SessionMailPageGap[] = [];
  late?: SessionLiveCopy;
  #box: Box = { store: "m1", stored: [], before: [], place: 0n };
  #log: Log = { name: "l1", places: new Map(), seq: 0n, list: 1n };
  readonly #leftBoxes: Box[] = [];
  readonly #leftLogs: Log[] = [];
  #lost: string[] = [];
  #ids = 0;
  #boxes = 1;
  #logs = 1;
  #losses = 0;
  #isFallUntold = false;

  get store(): string {
    return this.#box.store;
  }

  get place(): bigint {
    return this.#box.place;
  }

  get last(): bigint {
    return this.#box.stored.at(-1)?.spot.seq ?? 0n;
  }

  get log(): string {
    return this.#log.name;
  }

  get list(): bigint {
    return this.#log.list;
  }

  get visible(): readonly SessionMailCopy[] {
    return this.#box.stored.flatMap(({ copy, isHidden }) =>
      copy === undefined || isHidden ? [] : [copy]
    );
  }

  storesList(): void {
    this.#log.list += 1n;
  }

  losesList(): boolean {
    if (this.#log.list === 1n) return false;
    this.#log.list -= 1n;
    return true;
  }

  stores(kind: Kind = "message", list_seq = this.list, id = `x${++this.#ids}`): SessionLiveCopy {
    const spot = this.#next(this.#log.places.get(id));
    this.#log.places.set(id, spot.log_seq);
    const name = { ...spot, session: SESSION, message_id: id, before: spot.seq - 1n, list_seq };
    const copy = copyOf(kind, name);
    this.#box.stored.push({ spot, copy, isHidden: false });
    return { mailbox_id: this.store, copy };
  }

  storesAgain(which: 0 | -1): SessionLiveCopy | undefined {
    const known = this.visible.filter(({ message_id: id }) => this.#log.places.has(id));
    return this.#copiesAgain(known.at(which)?.message_id);
  }

  storesLost(): SessionLiveCopy | undefined {
    const id = this.#lost.shift();
    return id !== undefined && this.#log.places.has(id) ? this.#copiesAgain(id) : undefined;
  }

  storesGap(): SessionLiveCopy {
    const spot = this.#next();
    this.#box.stored.push({ spot, isHidden: false });
    this.notesGap(spot.seq);
    return { mailbox_id: this.store, copy: { kind: "gap", seq: spot.seq } };
  }

  losesNext(): boolean {
    this.notesGap(this.last + 1n);
    return true;
  }

  joinsGaps(): boolean {
    if (this.gaps.length === 0) return false;
    const last = this.gaps.findLast(({ last_lost }) => last_lost !== undefined)?.last_lost;
    this.gaps = [];
    this.notesGap(last);
    return true;
  }

  notesGap(last_lost?: bigint): SessionMailPageGap {
    this.#losses += 1;
    const gap = {
      gap_id: hexId("gap", this.#losses),
      kind: "lost",
      session: SESSION,
      mailbox_id: this.store,
      since: 1,
      ...(last_lost === undefined ? {} : { last_lost }),
    };
    this.gaps.push(gap);
    return gap;
  }

  hides(isHidden: boolean): boolean {
    const one = this.#box.stored.find(
      (other) => other.copy !== undefined && other.isHidden !== isHidden
    );
    if (one !== undefined) one.isHidden = isHidden;
    return one !== undefined;
  }

  page(request: Omit<SessionMailRequest, "request_id">, how: How): SessionMailPage | undefined {
    if (request.mailbox_id !== undefined && request.mailbox_id !== this.store) return undefined;
    const from = request.after.get(SESSION) ?? this.place;
    const known = how === "behind" && this.last > from ? this.last - 1n : this.last;
    const all = this.visible.filter(({ seq }) => seq > from && seq <= known);
    const isLong = how === "waits long before a copy";
    const unjudged = isLong || how === "waits before a copy" ? all.pop() : undefined;
    const isStuck = how === "says more in vain";
    const copies = isStuck ? [] : all.slice(0, PAGE_MAX);
    const more = isStuck || all.length > copies.length;
    const end = more ? (copies.at(-1)?.seq ?? from) : unjudged && unjudged.seq - 1n;
    const through = this.spotAt(end ?? known);
    const waits = !more && (unjudged !== undefined || through.seq < (request.reach ?? 0n));
    return {
      mailbox_id: this.store,
      log_id: this.log,
      through: new Map([[SESSION, through]]),
      copies,
      gaps: [...this.gaps],
      given_again: [],
      more,
      ...(waits ? { retry_after_ms: isLong ? WAIT_LONG_MS : WAIT_MS } : {}),
      ...(request.after.size === 0 && this.handled !== null ? { host_handled: this.handled } : {}),
    };
  }

  receives(receipt: Receipt, isHeldBack: boolean): SessionPlace | undefined {
    if (receipt.store !== this.store) return undefined;
    this.#remembers();
    const { spot } = receipt;
    if (spot !== undefined) this.#isFallUntold = false;
    if (!isHeldBack && spot !== undefined && spot.seq > this.place) this.#box.place = spot.seq;
    if (receipt.handled !== null && isNewer(receipt.handled, this.handled, this.log))
      this.handled = receipt.handled;
    const named = new Set(receipt.gaps.map(({ gap_id }) => gap_id));
    this.gaps = this.gaps.filter((gap) => !named.has(gap.gap_id));
    return this.spotAt(this.place);
  }

  confirmsElsewhere(which: "one" | "all"): boolean {
    if (this.place === this.last) return false;
    this.#remembers();
    this.#box.place = which === "one" ? this.place + 1n : this.last;
    return true;
  }

  confirmsGapsElsewhere(): boolean {
    const isGap = this.gaps.length > 0;
    this.gaps = [];
    this.#isFallUntold ||= isGap;
    return isGap;
  }

  showsFall(isFromPlace: boolean): boolean {
    const isShown = isFromPlace && this.visible.some(({ seq }) => seq > this.place);
    return isShown || !this.#isFallUntold;
  }

  restoresRecords(): boolean {
    const before = this.#box.before.pop();
    if (before === undefined) return false;
    const present = new Set(this.gaps.map(({ gap_id }) => gap_id));
    this.#box.place = before.place;
    this.gaps.push(...before.gaps.filter((gap) => !present.has(gap.gap_id)));
    this.notesGap();
    return true;
  }

  restoresMailboxes(): boolean {
    this.#boxes += 1;
    const stored = this.#box.stored.slice(0, -2).map((one) => ({ ...one }));
    this.#leaves({ store: `m${this.#boxes}`, stored, before: [], place: 0n });
    return true;
  }

  returnsMailbox(): boolean {
    const box = this.#leftBoxes.pop();
    if (box !== undefined) this.#leaves(box);
    return box !== undefined;
  }

  restoresLog(): boolean {
    this.#logs += 1;
    const { places, seq } = this.#log;
    this.#leftLogs.push(this.#log);
    const kept = [...places].filter(([, place]) => place <= seq / 2n);
    this.#log = { name: `l${this.#logs}`, places: new Map(kept), seq: seq / 2n, list: 1n };
    this.notesGap();
    return true;
  }

  returnsLog(): boolean {
    const log = this.#leftLogs.pop();
    if (log === undefined) return false;
    this.#leftLogs.push(this.#log);
    this.#log = log;
    this.notesGap();
    return true;
  }

  spotAt(seq: bigint): SessionPlace {
    const none = { seq: 0n, log_seq: 0n, log_id: this.log };
    return this.#box.stored.find(({ spot }) => spot.seq === seq)?.spot ?? none;
  }

  #leaves(next: Box): void {
    const left = this.#box;
    const copy = this.visible.at(-1);
    if (copy !== undefined) this.late = { mailbox_id: left.store, copy };
    const kept = new Set(next.stored.map((one) => one.copy?.message_id));
    const ids = left.stored.flatMap(({ copy: one }) => (one === undefined ? [] : [one.message_id]));
    this.#lost = [...new Set(ids)].filter((id) => !kept.has(id));
    this.#leftBoxes.push(left);
    this.#box = next;
    this.notesGap();
  }

  #remembers(): void {
    this.#box.before.push({ place: this.place, gaps: [...this.gaps] });
  }

  #copiesAgain(id: string | undefined): SessionLiveCopy | undefined {
    if (id === undefined) return undefined;
    const kind = [this.#box, ...this.#leftBoxes]
      .flatMap(({ stored }) => stored)
      .find(({ copy }) => copy?.message_id === id)?.copy?.kind;
    return this.stores(kind === "project_removed" ? "message" : kind, this.list, id);
  }

  #next(place?: bigint): SessionPlace {
    if (place === undefined) this.#log.seq += 5n;
    return { seq: this.last + 1n, log_seq: place ?? this.#log.seq, log_id: this.log };
  }
}
