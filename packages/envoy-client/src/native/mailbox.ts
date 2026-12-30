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

/** @internal A number that is gone over: a copy, the end of a page behind its last visible copy, or a settled place. */
export type Passed = SessionCopyId | (Spot & { readonly message_id?: undefined });

export interface Mailbox {
  readonly session: string;
  readonly store?: string;
  readonly leftStores: ReadonlyMap<string, readonly Passed[]>;
  readonly otherStore?: string;
  readonly reading: "none" | "stands" | "again";
  readonly version: number;
  readonly number: Spot;
  readonly passed: readonly Passed[];
  readonly lastHandled?: SessionCopyId;
  readonly identities: ReadonlyMap<
    string,
    { readonly highest: bigint; readonly completed?: "host" | "library" }
  >;
  readonly savedGaps: readonly SessionMailGap[];
  readonly reach: bigint;
  readonly rest: "none" | "more" | { readonly until: number };
  readonly answered?: Spot;
  readonly ownPlace?: Spot;
  readonly sentPlace?: bigint;
  readonly isReadOwed?: true;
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
    leftStores: new Map(),
    reading: "none",
    version: 0,
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    passed: [],
    identities: new Map(),
    savedGaps: [],
    reach: 0n,
    rest: "none",
  };
}

const higher = (a: bigint, b = 0n): bigint => (a > b ? a : b);

const lastCopy = ({ passed }: Mailbox): bigint | undefined =>
  passed.filter(({ message_id }) => message_id !== undefined).at(-1)?.seq;

export function cut(state: Mailbox): Mailbox {
  return {
    ...state,
    reading: "none",
    version: state.version + 1,
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    reach: higher(state.reach, lastCopy(state)),
    rest: typeof state.rest === "object" ? state.rest : "none",
  };
}

/** A recovery has begun: no page counts that was asked for before it, and one that is asked for after it has to come. */
export function outdateReads(state: Mailbox): Mailbox {
  return { ...state, version: state.version + 1, isReadOwed: true };
}

export function reread(state: Mailbox): Mailbox {
  if (state.reading !== "stands") return state;
  return {
    ...state,
    reading: "again",
    version: state.version + 1,
    reach: higher(higher(state.reach, state.number.seq), lastCopy(state)),
  };
}

export function otherMailbox(state: Mailbox, store: string): Mailbox {
  if (state.store === store) return state;
  if (state.leftStores.has(store))
    return state.otherStore === undefined ? { ...state, otherStore: store } : state;
  return move(state, store);
}

/** The messages that a mailbox still had open when it was left. */
const heldBy = (leftStores: Mailbox["leftStores"]): ReadonlySet<string | undefined> =>
  new Set([...leftStores.values()].flat().map(({ message_id }) => message_id));

/**
 * Each mailbox that was left keeps the numbers of what is unfinished there: a page can lead back to it. Until then its
 * messages stay known too, since the present mailbox can show them again.
 */
function move(state: Mailbox, store: string): Mailbox {
  const leftStores = new Map(state.leftStores);
  if (state.store !== undefined)
    leftStores.set(
      state.store,
      state.passed.filter((one) => isUnfinished(state, one))
    );
  const held = heldBy(leftStores);
  leftStores.delete(store);
  return {
    ...newMailbox(state.session),
    store,
    leftStores,
    passed: state.leftStores.get(store) ?? [],
    ...(state.otherStore === undefined || state.otherStore === store
      ? {}
      : { otherStore: state.otherStore }),
    version: state.version + 1,
    identities: new Map(
      [...state.identities]
        .filter(([id, { completed }]) => completed !== undefined || held.has(id))
        .map(([id, known]) => [id, { ...known, highest: 0n }])
    ),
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
  const id = "message_id" in copy ? copy.message_id : undefined;
  const observed = (current: Mailbox): Mailbox => ({
    ...current,
    ...(id === undefined ? {} : hear(current, [{ message_id: id, seq: copy.seq }])),
    reach: higher(copy.seq, current.reach),
  });
  if (state.store === undefined)
    return { state: observed({ ...state, store: live.mailbox_id }), kind: "read" };
  if (state.store !== live.mailbox_id) {
    const next = otherMailbox(state, live.mailbox_id);
    return { state: next, kind: next.store === state.store ? "read" : "mailbox" };
  }
  const heard = observed(state);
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
    kind: gate.isKnown || isComplete(state, copy.message_id) ? "known" : "give",
    state: advance({
      ...heard,
      reach: heard.reach > copy.seq ? heard.reach : 0n,
      number: { seq: copy.seq, log_seq: copy.log_seq, log_id: copy.log_id },
      passed: [...state.passed, identity(copy)],
    }),
  };
}

function hear(
  state: Mailbox,
  copies: readonly Pick<SessionCopyId, "message_id" | "seq">[]
): Pick<Mailbox, "identities"> {
  const identities = new Map(state.identities);
  for (const { message_id: id, seq } of copies) {
    const known = identities.get(id);
    if (known === undefined || seq > known.highest) identities.set(id, { ...known, highest: seq });
  }
  return { identities };
}

function numbersOf(state: Mailbox, { mailbox_id, copies }: SessionMailPage): Mailbox {
  const higherOnes = copies.filter(
    ({ message_id, seq }) => seq > (state.identities.get(message_id)?.highest ?? seq)
  );
  return mailbox_id !== state.store || higherOnes.length === 0
    ? state
    : { ...state, ...hear(state, higherOnes) };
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
  const hasUnread = state.rest !== "none" || state.reach > state.number.seq;
  if (!fromPlace && !hasUnread && !state.isReadOwed && !options.gaps) return undefined;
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
  random: () => number,
  readOpen = false
): {
  readonly kind: "page" | "stale" | "unreadable";
  readonly state: Mailbox;
  readonly gaps: readonly SessionMailPageGap[];
  readonly copies: readonly SessionMailCopy[];
  readonly isPastGaps?: boolean;
} {
  const isDone =
    state.reading === "stands" && after.after.size === 0 && after.otherStore === undefined;
  const isOtherStore = state.store !== undefined && state.store !== page.mailbox_id;
  const isOld = after.version !== state.version;
  const isUnnamed = after.mailbox_id === undefined;
  if (
    isOtherStore &&
    isUnnamed &&
    (isOld ? !state.leftStores.has(page.mailbox_id) : isDone || after.isFirst)
  )
    return {
      kind: "stale",
      state: { ...state, otherStore: page.mailbox_id },
      gaps: [],
      copies: [],
    };
  if (isDone || isOld || !(isUnnamed || after.mailbox_id === page.mailbox_id))
    return {
      kind: "stale",
      state: heldBack(numbersOf(state, page), page, now, random),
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
  let current = isOtherStore ? move(state, page.mailbox_id) : state;
  const { answered, ownPlace, ...unplaced } = current;
  const isReached = (place: Spot | undefined): place is Spot =>
    place !== undefined && (from !== undefined || through.seq >= place.seq);
  const isBack = from === undefined && page.copies.some(({ seq }) => seq <= (answered?.seq ?? 0n));
  const isOwn = page.copies.every(
    ({ seq, message_id }) => seq > (ownPlace?.seq ?? 0n) || isComplete(current, message_id)
  );
  current = {
    ...unplaced,
    ...(isReached(answered) && !isBack ? { answered } : {}),
    ...(isReached(ownPlace) && isOwn
      ? { ownPlace: ownPlace.seq === through.seq ? through : ownPlace }
      : {}),
  };
  const lastHandled = handled(current);
  const number = from === undefined || through.seq >= current.number.seq ? through : current.number;
  const known = new Set([
    ...keep,
    ...[...current.identities]
      .filter(([, { completed }]) => completed !== undefined)
      .map(([id]) => id),
  ]);
  const fresh: SessionMailCopy[] = [];
  for (const copy of page.copies) {
    if (!known.has(copy.message_id)) fresh.push(copy);
    known.add(copy.message_id);
  }
  const { otherStore, isReadOwed, ...reading } = current;
  const identities = new Map(hear(current, page.copies).identities);
  if (from === undefined) {
    const shown = new Set(page.copies.map(({ message_id }) => message_id));
    for (const [id, one] of identities)
      if (
        one.completed === undefined &&
        one.highest <= through.seq &&
        !keep.has(id) &&
        !shown.has(id)
      )
        identities.delete(id);
  }
  const next = advance({
    ...reading,
    ...(otherStore !== undefined && after.otherStore !== otherStore ? { otherStore } : {}),
    store: page.mailbox_id,
    number,
    reading: "stands" as const,
    reach: number.seq >= current.reach ? 0n : current.reach,
    passed: pass(
      from === undefined
        ? current.passed.filter(
            ({ message_id }) => message_id !== undefined && keep.has(message_id)
          )
        : current.passed,
      page.copies,
      through
    ),
    identities,
    ...(lastHandled === null ? {} : { lastHandled }),
    rest: until !== undefined ? { until } : page.more ? ("more" as const) : ("none" as const),
  });
  return {
    kind: "page",
    state: readOpen ? next : retire(next),
    copies: fresh,
    gaps: newGaps(current, after, page),
    isPastGaps:
      page.copies.some(({ session }) => session === state.session) ||
      (from !== undefined && through.seq > from) ||
      (!page.more && page.retry_after_ms === undefined),
  };
}

function pass(
  before: readonly Passed[],
  copies: readonly SessionMailCopy[],
  through: Spot
): readonly Passed[] {
  const passed = new Map(before.map((one) => [one.seq, one]));
  for (const copy of copies) passed.set(copy.seq, identity(copy));
  if (!passed.has(through.seq)) passed.set(through.seq, spotOf(through));
  return [...passed.values()].sort((a, b) => (a.seq < b.seq ? -1 : 1));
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
  const before = state.identities.get(id);
  const identities = new Map(state.identities);
  identities.set(id, {
    highest: before?.highest ?? 0n,
    completed: byHost || before?.completed === "host" ? "host" : "library",
  });
  return advance({ ...state, identities });
}

/** Whether the host or the library has finished this message in the current run. */
export function isComplete(state: Mailbox, id: string): boolean {
  return state.identities.get(id)?.completed !== undefined;
}

const isUnfinished = (state: Mailbox, { message_id }: Passed): boolean =>
  message_id !== undefined && !isComplete(state, message_id);

function advance(state: Mailbox): Mailbox {
  if (state.reading === "none") return state;
  let ownPlace = state.ownPlace;
  for (const one of state.passed) {
    if (one.seq > state.number.seq || isUnfinished(state, one)) break;
    if (ownPlace === undefined || one.seq > ownPlace.seq) ownPlace = spotOf(one);
  }
  return ownPlace === undefined || ownPlace === state.ownPlace ? state : { ...state, ownPlace };
}

export function standingPlace(state: Mailbox): Spot | undefined {
  return state.reading === "none" ? undefined : state.ownPlace;
}

export function place(state: Mailbox): Spot | undefined {
  const at = standingPlace(state);
  return at !== undefined && (state.answered === undefined || at.seq > state.answered.seq)
    ? at
    : undefined;
}

/** A receipt that names this place goes out. */
export function sendPlace(state: Mailbox, spot: Spot | undefined): Mailbox {
  return spot === undefined ? state : { ...state, sentPlace: higher(spot.seq, state.sentPlace) };
}

/** Whether the owed place is one that no receipt has named yet. Only one that goes again has to wait. */
export function isPlaceNew(state: Mailbox): boolean {
  const owed = place(state);
  return owed !== undefined && (state.sentPlace === undefined || owed.seq > state.sentPlace);
}

export function handled(state: Mailbox): SessionCopyId | null {
  let highest = state.lastHandled ?? null;
  for (const copy of state.passed) {
    if (
      copy.message_id === undefined ||
      state.identities.get(copy.message_id)?.completed !== "host"
    )
      continue;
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
        : state.passed.find(({ seq }) => seq === candidate.seq);
  if (own === undefined || own.log_seq !== candidate.log_seq || own.log_id !== candidate.log_id)
    return false;
  if (state.passed.some((one) => one.seq <= candidate.seq && isUnfinished(state, one)))
    return false;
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
  const next = {
    ...state,
    answered,
    savedGaps: state.savedGaps.filter((saved) => !gaps.some((gap) => sameGap(saved, gap))),
  };
  return readOpen ? next : retire(next);
}

/** Forgets what both places have passed. The last such place stays as the start of what is finished behind it. */
function retire(state: Mailbox): Mailbox {
  const { answered, ownPlace } = state;
  if (answered === undefined || ownPlace === undefined || state.reading === "none") return state;
  const settled = ownPlace.seq > answered.seq ? answered : ownPlace;
  const lastHandled = handled(state);
  const isLeft = (seq: bigint): boolean => seq > settled.seq;
  const held = heldBy(state.leftStores);
  return {
    ...state,
    passed: [spotOf(settled), ...state.passed.filter(({ seq }) => isLeft(seq))],
    identities: new Map(
      [...state.identities].filter(
        ([id, { highest, completed }]) =>
          completed === undefined || highest === 0n || isLeft(highest) || held.has(id)
      )
    ),
    ...(lastHandled === null ? {} : { lastHandled }),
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

function spotOf({ seq, log_seq, log_id }: Spot): Spot {
  return { seq, log_seq, log_id };
}
