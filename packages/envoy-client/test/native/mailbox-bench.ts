import type {
  SessionGapId,
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
  SessionMessageCopy,
} from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  cut,
  giveUpRead,
  hearReach,
  isNext,
  isReadHeard,
  isSafe,
  type Mailbox,
  newMailbox,
  otherMailbox,
  outdateReads,
  pageShown,
  place,
  type ReadCall,
  type ReceiptCall,
  readSent,
  reread,
  type Spot,
  saveGap,
  sendPlace,
  standingPlace,
  takePage,
} from "../../src/native/mailbox";
import { NO_OTHERS, readOfAll } from "../../src/native/other-mailboxes";
import { hexId } from "./hex-id";

export const spot = (seq: number, log_seq = seq * 10, log_id = "l1"): Spot => ({
  seq: BigInt(seq),
  log_seq: BigInt(log_seq),
  log_id,
});

export const copy = (seq: number, message_id = `m${seq}`, log_id = "l1"): SessionMessageCopy => ({
  ...spot(seq, seq * 10, log_id),
  session: "s",
  message_id,
  before: BigInt(seq - 1),
  list_seq: 9n,
  kind: "message",
  first_at: 0,
  publication_digest: "a".repeat(64),
  publisher: "publisher",
  mention_dedupe_keys: new Map(),
  origin_subject: "notifications.topic",
  origin_project: "PROJECT",
  body: "{}",
});

export const gap: SessionMailPageGap = {
  gap_id: hexId("gap"),
  kind: "lost",
  session: "s",
  mailbox_id: "m1",
  since: 10,
};
export const range = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, at) => copy(from + at));
export const ids = (copies: readonly { readonly message_id?: string }[]) =>
  copies.flatMap(({ message_id }) => message_id ?? []);

export const mailPage = (
  copies: readonly SessionMailCopy[] = [],
  through: Spot | undefined = spot(45),
  changes: Partial<SessionMailPage> = {}
): SessionMailPage => ({
  mailbox_id: "m1",
  log_id: "l1",
  through: new Map(through === undefined ? [] : [["s", through]]),
  copies,
  gaps: [],
  given_again: [],
  more: false,
  ...changes,
});

export const live = (
  changes: Partial<SessionMessageCopy> = {},
  mailbox_id = "m1"
): SessionLiveCopy => ({
  mailbox_id,
  copy: { ...copy(41), before: 40n, ...changes },
});
export const gate = {
  now: 0,
  firstList: { log_id: "l1", list_seq: 9n, write: hexId("list") },
  isFree: true,
  isKnown: false,
  hasWaiting: false,
};
export const free = { now: 0, isFree: true };
type Wanted = Parameters<typeof readOfAll>[1];
const readOf = (mailbox: Mailbox, wish: Wanted): ReadCall | undefined =>
  readOfAll({ mailbox, others: NO_OTHERS }, wish);

export function wanted(state: Mailbox, options: Wanted) {
  const call = readOf(state, options);
  if (call === undefined) return undefined;
  const { moment, ...seen } = call;
  return seen;
}

export interface Asked {
  readonly state: Mailbox;
  readonly call: ReadCall;
}

export function ask(state: Mailbox, options: Wanted = free): Asked {
  const call = readOf(state, options);
  if (call === undefined) throw new Error("no read is due");
  return { state: readSent(state, call, options.now), call };
}

export function askNow(state: Mailbox): Asked {
  const call = readOf(state, { now: Infinity, isFree: true, gaps: true });
  if (call === undefined) throw new Error("no read is due");
  return { state: readSent(state, call, 0), call };
}

export function askUnnamed(state: Mailbox): Asked {
  const asked = askNow(state);
  const { mailbox_id, reach, ...call } = asked.call;
  return { ...asked, call };
}

export function take(
  { state, call }: Asked,
  page: SessionMailPage,
  {
    keep = new Set(),
    now = 0,
    random = () => 0,
  }: {
    readonly keep?: ReadonlySet<string>;
    readonly now?: number;
    readonly random?: () => number;
  } = {}
) {
  return takePage(state, call, page, keep, now, random);
}

export function answer(
  asked: Asked,
  copies: readonly SessionMailCopy[],
  through: number,
  { store = "m1", keep = [] }: { readonly store?: string; readonly keep?: readonly string[] } = {}
) {
  return take(asked, mailPage(copies, spot(through), { mailbox_id: store }), {
    keep: new Set(keep),
  });
}

export function page(
  state: Mailbox,
  copies: readonly SessionMailCopy[],
  through = 45,
  keep: ReadonlySet<string> = new Set()
) {
  return take(askNow(state), mailPage(copies, spot(through), { mailbox_id: state.store ?? "m1" }), {
    keep,
  });
}

export function numbered(
  state: Mailbox,
  copies: readonly SessionMailCopy[],
  through: number,
  changes: Partial<SessionMailPage> = {},
  now = 0
) {
  return take(
    askNow(state),
    mailPage(copies, spot(through), { mailbox_id: state.store ?? "m1", ...changes }),
    { now }
  );
}

export const ready = (): Mailbox => page(newMailbox("s"), [], 40).state;
export const started = (...copies: readonly SessionMessageCopy[]): Mailbox =>
  page(newMailbox("s"), copies, Number(copies.at(-1)?.seq ?? 0n)).state;

export const confirmed = (
  state: Mailbox,
  place: Spot,
  gaps: readonly SessionGapId[] = [],
  store = "m1"
): Mailbox => acknowledge(state, { mailbox_id: store, gaps }, place, 0);
export const numberOf = (state: Mailbox, id: string): bigint | undefined =>
  state.identities.get(id)?.numbers.get(state.store ?? "");

export function mailOf(state: Mailbox) {
  const { reads, readsFrom, doubted, tries, pages, storeFrom, ...rest } = state;
  return rest;
}

export const withMore = (state: Mailbox): Mailbox => ({ ...state, hasMore: true });
export const withWait = (state: Mailbox, until: number): Mailbox => ({
  ...state,
  hasMore: true,
  waits: [
    { store: state.store ?? "m1", until, read: state.reads, page: state.pages, saysMore: true },
  ],
});

interface Receipt extends ReceiptCall {
  readonly place?: bigint;
  readonly spot?: Spot;
}

export class MailboxRun {
  now = 0;
  readonly given: string[] = [];
  readonly told: SessionMailPageGap[] = [];
  #state: Mailbox = newMailbox("s");
  readonly #host = new Map<string, { readonly store: string; readonly spot: Spot }>();
  readonly #receipts = new Map<Receipt, Receipt>();

  get state(): Mailbox {
    return this.#state;
  }

  isReadDue(options: Partial<Wanted> = {}): boolean {
    return readOf(this.#state, { now: this.now, isFree: true, ...options }) !== undefined;
  }

  asks(options: Partial<Wanted> = {}): ReadCall {
    const call = readOf(this.#state, { now: this.now, isFree: true, ...options });
    if (call === undefined) throw new Error("no read is due");
    this.#state = readSent(this.#state, call, this.now);
    return call;
  }

  isAnswered(
    read: ReadCall,
    copies: readonly SessionMailCopy[],
    through: number,
    changes: Partial<SessionMailPage> = {}
  ) {
    const page = mailPage(copies, spot(through), changes);
    if (isReadHeard(this.#state, read, this.now))
      for (const [sent, receipt] of this.#receipts)
        this.#receipts.set(sent, pageShown(this.#state, receipt, read, page));
    const next = takePage(this.#state, read, page, new Set(this.#host.keys()), this.now, () => 0);
    this.#state = next.state;
    this.#gives(next.copies, page.mailbox_id);
    this.told.push(...next.gaps);
    return next;
  }

  reads(
    copies: readonly SessionMailCopy[],
    through: number,
    changes: Partial<SessionMailPage> = {}
  ) {
    return this.isAnswered(this.asks({ gaps: true }), copies, through, changes);
  }

  givesUp(read: ReadCall): void {
    this.#state = giveUpRead(this.#state, read);
  }

  hears(copy: SessionMessageCopy, store = "m1"): string {
    const isKnown = this.#host.has(copy.message_id);
    const next = isNext(
      this.#state,
      { mailbox_id: store, copy },
      { ...gate, now: this.now, isKnown }
    );
    this.#state = next.state;
    if (next.kind === "give") this.#gives([copy], store);
    return next.kind;
  }

  beats(newest: number, store = "m1"): void {
    this.names(store);
    this.#state = hearReach(this.#state, store, BigInt(newest));
  }

  names(store: string): void {
    this.#state = otherMailbox(this.#state, store);
  }

  handles(id: string): void {
    this.#host.delete(id);
    this.#state = complete(this.#state, id, true);
  }

  putsOff(id: string): void {
    this.#host.delete(id);
    this.#state = reread(this.#state);
  }

  saves(gap: SessionMailPageGap): void {
    this.#state = saveGap(this.#state, gap);
  }

  sends(): Receipt | undefined {
    const { store, savedGaps: gaps } = this.#state;
    if (place(this.#state) === undefined && gaps.length === 0) return undefined;
    const spot = standingPlace(this.#state);
    const row = [...this.#host].map(([id, one]) => ({ id, ...one }));
    if (store === undefined || !isSafe(this.#state, row, new Map(), spot)) return undefined;
    this.#state = sendPlace(this.#state, spot);
    const receipt: Receipt = {
      mailbox_id: store,
      gaps,
      ...(spot === undefined ? {} : { spot, place: spot.seq }),
    };
    this.#receipts.set(receipt, receipt);
    return receipt;
  }

  isConfirmed(sent: Receipt | undefined, answered = sent?.spot): void {
    if (sent === undefined || answered === undefined) throw new Error("no receipt is out");
    const receipt = this.#receipts.get(sent) ?? sent;
    this.#receipts.delete(sent);
    this.#state = acknowledge(this.#state, receipt, answered, this.now);
  }

  connects(): void {
    this.#state = cut(this.#state);
  }

  recovers(): void {
    this.#state = outdateReads(this.#state);
  }

  #gives(copies: readonly SessionMailCopy[], store: string): void {
    for (const copy of copies) {
      this.given.push(copy.message_id);
      this.#host.set(copy.message_id, { store, spot: copy });
    }
  }
}
