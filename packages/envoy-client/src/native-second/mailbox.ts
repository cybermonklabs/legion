import type {
  SessionCopyId,
  SessionListBase,
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailGap,
  SessionMailPage,
  SessionMailPageGap,
  SessionMailRequest,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { pause } from "./wait";

export type Spot = SessionPlace;

export interface Mailbox {
  readonly session: string;
  readonly store?: string;
  readonly leftStores: ReadonlySet<string>;
  readonly otherStore?: string;
  readonly reading: "none" | "stands" | "again";
  readonly version: number;
  readonly number: Spot;
  readonly copies: readonly SessionCopyId[];
  readonly lastHandled?: SessionCopyId;
  readonly done: ReadonlyMap<string, { readonly byHost: boolean; readonly highest: bigint }>;
  readonly heardAt: ReadonlyMap<string, bigint>;
  readonly savedGaps: readonly SessionMailGap[];
  readonly reach: bigint;
  readonly rest: "none" | "more" | { readonly until: number };
  readonly answered?: Spot;
  readonly ownPlace?: Spot;
}

export interface LiveGate {
  readonly firstList: SessionListBase | undefined;
  readonly isOwn: boolean;
  readonly isFree: boolean;
  readonly isKnown: boolean;
  readonly hasWaiting: boolean;
}

export interface ReadCall extends Omit<SessionMailRequest, "request_id"> {
  readonly version: number;
  readonly isFirst?: true;
  readonly otherStore?: string;
  readonly confirmed?: readonly SessionMailGap[];
}

export interface Unfinished {
  readonly store: string;
  readonly spot: Spot;
}

export function newMailbox(session: string): Mailbox {
  return {
    session,
    leftStores: new Set(),
    reading: "none",
    version: 0,
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    copies: [],
    done: new Map(),
    heardAt: new Map(),
    savedGaps: [],
    reach: 0n,
    rest: "none",
  };
}

const higher = (a: bigint, b = 0n): bigint => (a > b ? a : b);

export function cut(state: Mailbox): Mailbox {
  return {
    ...state,
    reading: "none",
    version: state.version + 1,
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    reach: higher(state.reach, state.copies.at(-1)?.seq),
    rest: typeof state.rest === "object" ? state.rest : "none",
  };
}

export function outdateReads(state: Mailbox): Mailbox {
  return { ...state, version: state.version + 1 };
}

export function reread(state: Mailbox): Mailbox {
  if (state.reading !== "stands") return state;
  return {
    ...state,
    reading: "again",
    version: state.version + 1,
    reach: higher(higher(state.reach, state.number.seq), state.copies.at(-1)?.seq),
  };
}

export function otherMailbox(state: Mailbox, store: string): Mailbox {
  if (state.store === store) return state;
  if (state.leftStores.has(store))
    return state.otherStore === undefined ? { ...state, otherStore: store } : state;
  return move(state, store);
}

function move(state: Mailbox, store: string): Mailbox {
  return {
    ...newMailbox(state.session),
    store,
    leftStores: new Set(
      [...state.leftStores, ...(state.store === undefined ? [] : [state.store])].filter(
        (left) => left !== store
      )
    ),
    version: state.version + 1,
    done: new Map([...state.done].map(([id, done]) => [id, { ...done, highest: 0n }])),
    savedGaps: state.savedGaps,
  };
}

export function isNext(
  state: Mailbox,
  live:
    | SessionLiveCopy
    | {
        readonly mailbox_id: string;
        readonly copy: { readonly seq: bigint };
        readonly headers: "unreadable";
      },
  gate: LiveGate
): {
  readonly state: Mailbox;
  readonly kind: "give" | "known" | "read" | "list" | "mailbox" | "drop";
} {
  if (!gate.isOwn) return { state, kind: "drop" };
  const { copy } = live;
  if (state.store === undefined)
    return { state: { ...state, store: live.mailbox_id, reach: copy.seq }, kind: "read" };
  if (state.store !== live.mailbox_id) {
    const next = otherMailbox(state, live.mailbox_id);
    return { state: next, kind: next.store === state.store ? "read" : "mailbox" };
  }
  const id = "message_id" in copy ? copy.message_id : undefined;
  const heard = {
    ...(id === undefined ? state : heardCopy(state, id, copy.seq, gate.isKnown)),
    reach: higher(copy.seq, state.reach),
  };
  if ("headers" in live || !("log_id" in copy)) return { state: heard, kind: "read" };
  if (copy.kind === "unreadable" && (copy.list_seq === undefined || copy.word === undefined))
    return { state: heard, kind: "read" };
  if (gate.firstList !== undefined && copy.log_id !== gate.firstList.log_id) {
    return { state: heard, kind: "list" };
  }
  if (
    state.reading !== "stands" ||
    gate.firstList === undefined ||
    copy.list_seq === undefined ||
    copy.list_seq < gate.firstList.list_seq ||
    copy.before !== state.number.seq ||
    state.rest !== "none" ||
    gate.hasWaiting ||
    !gate.isFree
  )
    return { state: heard, kind: "read" };
  return {
    kind: gate.isKnown || state.done.has(copy.message_id) ? "known" : "give",
    state: {
      ...heard,
      reach: heard.reach > copy.seq ? heard.reach : 0n,
      number: { seq: copy.seq, log_seq: copy.log_seq, log_id: copy.log_id },
      copies: [...state.copies, identity(copy)],
    },
  };
}

function heardCopy(state: Mailbox, id: string, seq: bigint, isOpen: boolean): Mailbox {
  const known = state.done.get(id);
  if (known !== undefined)
    return seq <= known.highest
      ? state
      : { ...state, done: new Map(state.done).set(id, { ...known, highest: seq }) };
  if (!isOpen || seq <= (state.heardAt.get(id) ?? 0n)) return state;
  return { ...state, heardAt: new Map(state.heardAt).set(id, seq) };
}

export function readWanted(
  state: Mailbox,
  options: {
    readonly now: number;
    readonly isFree: boolean;
    readonly hasWaiting?: boolean;
    readonly listDue?: boolean;
    readonly until?: number;
    readonly gaps?: boolean;
  }
): ReadCall | undefined {
  if (options.listDue || options.now < (options.until ?? 0)) return undefined;
  if (typeof state.rest === "object" && options.now < state.rest.until) return undefined;
  const reset = state.reading !== "stands";
  const checkingStore = state.otherStore !== undefined;
  const fromPlace = reset || checkingStore;
  if (!reset && (!options.isFree || options.hasWaiting)) return undefined;
  if (!fromPlace && state.rest === "none" && state.reach <= state.number.seq && !options.gaps)
    return undefined;
  return {
    version: state.version,
    ...(state.store === undefined ? { isFirst: true } : {}),
    ...(checkingStore ? { otherStore: state.otherStore } : {}),
    ...(!checkingStore && state.store !== undefined && (!fromPlace || state.reach > 0n)
      ? { mailbox_id: state.store }
      : {}),
    after: new Map(fromPlace ? [] : [[state.session, state.number.seq]]),
    ...(!checkingStore && state.reach > 0n ? { reach: state.reach } : {}),
  };
}

export function takePage(
  state: Mailbox,
  after: ReadCall,
  page: SessionMailPage,
  keep: ReadonlySet<string>,
  now: number,
  random: () => number
): {
  readonly kind: "page" | "stale" | "unreadable";
  readonly state: Mailbox;
  readonly gaps: readonly SessionMailPageGap[];
  readonly copies: readonly SessionMailCopy[];
  readonly isPastGaps?: boolean;
} {
  if (
    after.version !== state.version ||
    (after.mailbox_id !== undefined && after.mailbox_id !== page.mailbox_id)
  ) {
    return { kind: "stale", state: heldBack(state, page, now, random), gaps: [], copies: [] };
  }
  if (after.isFirst && state.store !== undefined && state.store !== page.mailbox_id)
    return {
      kind: "stale",
      state: { ...state, otherStore: page.mailbox_id },
      gaps: [],
      copies: [],
    };
  const through = page.through.get(state.session);
  const from = after.after.get(state.session);
  if (
    (through === undefined && !page.more && page.retry_after_ms === undefined) ||
    (page.more && (through === undefined || through.seq <= (from ?? 0n)))
  )
    return { kind: "unreadable", state, gaps: [], copies: [] };
  const until =
    page.retry_after_ms === undefined ? undefined : pause(page.retry_after_ms, now, random).until;
  if (through === undefined) {
    return {
      kind: "page",
      state: { ...state, rest: { until: until ?? now } },
      gaps: newGaps(state, after, page),
      copies: [],
    };
  }
  let current =
    state.store !== undefined && state.store !== page.mailbox_id
      ? move(state, page.mailbox_id)
      : state;
  const { answered, ownPlace, ...unplaced } = current;
  const stands = (place: Spot | undefined): place is Spot =>
    place !== undefined &&
    (from !== undefined ||
      (through.seq >= place.seq &&
        page.copies.every(
          ({ seq, message_id }) => seq > place.seq || current.done.has(message_id)
        )));
  current = {
    ...unplaced,
    ...(stands(answered) ? { answered } : {}),
    ...(stands(ownPlace) ? { ownPlace } : {}),
  };
  const lastHandled = handled(current);
  const number = from === undefined || through.seq > current.number.seq ? through : current.number;
  const copies =
    from === undefined
      ? current.copies.filter(({ message_id }) => keep.has(message_id))
      : [...current.copies];
  const done = new Map(current.done);
  const fresh: SessionMailCopy[] = [];
  const knownIds = new Set(keep);
  for (const copy of page.copies) {
    const known = done.get(copy.message_id);
    if (known !== undefined && copy.seq > known.highest)
      done.set(copy.message_id, { ...known, highest: copy.seq });
    if (current.answered !== undefined && copy.seq <= current.answered.seq) continue;
    if (!knownIds.has(copy.message_id) && !done.has(copy.message_id)) {
      fresh.push(copy);
      knownIds.add(copy.message_id);
    }
    if (!copies.some((old) => old.seq === copy.seq)) copies.push(identity(copy));
  }
  copies.sort((a, b) => (a.seq < b.seq ? -1 : a.seq > b.seq ? 1 : 0));
  const { otherStore, ...reading } = current;
  const next = {
    ...reading,
    ...(otherStore !== undefined && after.otherStore !== otherStore ? { otherStore } : {}),
    store: page.mailbox_id,
    number,
    reading: "stands" as const,
    reach: number.seq >= current.reach ? 0n : current.reach,
    copies,
    done,
    ...(lastHandled === null ? {} : { lastHandled }),
    rest: until !== undefined ? { until } : page.more ? ("more" as const) : ("none" as const),
  };
  return {
    kind: "page",
    state: retire(next),
    copies: fresh,
    gaps: newGaps(current, after, page),
    isPastGaps:
      page.copies.some(({ session }) => session === state.session) ||
      (from !== undefined && through.seq > from) ||
      (!page.more && page.retry_after_ms === undefined),
  };
}

function newGaps(
  { savedGaps }: Mailbox,
  { confirmed = [] }: ReadCall,
  page: SessionMailPage
): readonly SessionMailGap[] {
  const known = [...savedGaps, ...confirmed];
  return page.gaps.filter((gap) => !known.some((saved) => sameGap(saved, gap)));
}

/** @internal A page can name a gap that was confirmed after the page was asked for. */
export function confirmIn(read: ReadCall, gaps: readonly SessionMailGap[]): ReadCall {
  return { ...read, confirmed: [...(read.confirmed ?? []), ...gaps] };
}

function heldBack(
  state: Mailbox,
  { mailbox_id, retry_after_ms }: SessionMailPage,
  now: number,
  random: () => number
): Mailbox {
  if (retry_after_ms === undefined || mailbox_id !== state.store) return state;
  const { until } = pause(retry_after_ms, now, random);
  return typeof state.rest === "object" && state.rest.until >= until
    ? state
    : { ...state, rest: { until } };
}

export function complete(state: Mailbox, id: string, byHost: boolean): Mailbox {
  const done = new Map(state.done);
  const before = done.get(id);
  const heardAt = new Map(state.heardAt);
  let highest = higher(before?.highest ?? 0n, heardAt.get(id));
  for (const copy of state.copies)
    if (copy.message_id === id && copy.seq > highest) highest = copy.seq;
  done.set(id, { byHost: byHost || (before?.byHost ?? false), highest });
  heardAt.delete(id);
  return { ...state, done, heardAt };
}

export function standingPlace(state: Mailbox): Spot | undefined {
  if (state.reading === "none") return undefined;
  let at = state.ownPlace;
  for (const { seq, log_seq, log_id, message_id } of state.copies) {
    if (seq > state.number.seq) break;
    if (!state.done.has(message_id)) return at;
    at = { seq, log_seq, log_id };
  }
  return at === undefined || state.number.seq > at.seq ? state.number : at;
}

export function place(state: Mailbox): Spot | undefined {
  const at = standingPlace(state);
  return at !== undefined && (state.answered === undefined || at.seq > state.answered.seq)
    ? at
    : undefined;
}

export function handled(state: Mailbox): SessionCopyId | null {
  let highest = state.lastHandled ?? null;
  for (const copy of state.copies) {
    if (!state.done.get(copy.message_id)?.byHost) continue;
    const isHigher =
      highest === null ||
      (copy.log_id === highest.log_id ? copy.log_seq > highest.log_seq : copy.seq > highest.seq);
    if (isHigher) highest = copy;
  }
  return highest;
}

export function isSafe(
  state: Mailbox,
  row: readonly Unfinished[],
  refusals: ReadonlyMap<string, Unfinished>,
  candidate: Spot | undefined
): boolean {
  if (state.reading === "none") return false;
  if (candidate === undefined) return true;
  if (candidate.seq > state.number.seq) return false;
  const own =
    candidate.seq === state.number.seq
      ? state.number
      : candidate.seq === state.ownPlace?.seq
        ? state.ownPlace
        : state.copies.find((copy) => copy.seq === candidate.seq);
  if (own === undefined || own.log_seq !== candidate.log_seq || own.log_id !== candidate.log_id)
    return false;
  for (const copy of state.copies)
    if (copy.seq <= candidate.seq && !state.done.has(copy.message_id)) return false;
  for (const unfinished of row)
    if (unfinished.store === state.store && unfinished.spot.seq <= candidate.seq) return false;
  for (const unfinished of refusals.values())
    if (unfinished.store === state.store && unfinished.spot.seq <= candidate.seq) return false;
  return true;
}

export function saveGap(state: Mailbox, { open_start, ...gap }: SessionMailPageGap): Mailbox {
  return state.savedGaps.some((saved) => sameGap(saved, gap))
    ? state
    : { ...state, savedGaps: [...state.savedGaps, gap] };
}

export function acknowledge(
  state: Mailbox,
  answered: Spot,
  gaps: readonly SessionMailGap[],
  readOpen: boolean,
  store: string
): Mailbox {
  if (store !== state.store) return state;
  const own = standingPlace(state);
  const settled = own !== undefined && own.seq > answered.seq ? answered : own;
  const next = {
    ...state,
    answered,
    ...(settled !== undefined && (state.ownPlace === undefined || settled.seq > state.ownPlace.seq)
      ? { ownPlace: settled }
      : {}),
    savedGaps: state.savedGaps.filter((saved) => !gaps.some((gap) => sameGap(saved, gap))),
  };
  return readOpen ? next : retire(next);
}

function retire(state: Mailbox): Mailbox {
  const { answered } = state;
  if (answered === undefined) return state;
  const lastHandled = handled(state);
  const done = new Map(state.done);
  for (const [id, entry] of done)
    if (entry.highest > 0n && entry.highest <= answered.seq) done.delete(id);
  return {
    ...state,
    done,
    ...(lastHandled === null ? {} : { lastHandled }),
    copies: state.copies.filter(
      ({ seq, message_id }) => seq > answered.seq || !state.done.has(message_id)
    ),
  };
}

function sameGap(a: SessionMailGap, b: SessionMailGap): boolean {
  return (
    a.kind === b.kind &&
    a.session === b.session &&
    a.mailbox_id === b.mailbox_id &&
    a.last_lost === b.last_lost &&
    a.since === b.since &&
    a.to === b.to
  );
}

function identity({ session, seq, log_seq, log_id, message_id }: SessionCopyId): SessionCopyId {
  return { session, seq, log_seq, log_id, message_id };
}
