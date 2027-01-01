import type {
  SessionCopyId,
  SessionGapId,
  SessionListBase,
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
  SessionMailRequest,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { pause } from "./wait";

export type Spot = SessionPlace;
/** @internal A number that is gone over: a copy, the end of a page behind its last visible copy, or a settled place. */
export type Passed = (SessionCopyId | (Spot & { readonly message_id?: undefined })) & {
  readonly isEarlier?: true;
  /** @internal It came live in line once so many reads had gone out. The page of none of them says whose its number is. */
  readonly since?: number;
  /** @internal The entry of the log that a page has under this number, where it does not show the message. */
  readonly entry?: bigint;
};

interface Dropped {
  readonly id?: string;
  readonly store: string;
  readonly seq: bigint;
  readonly since: number;
  readonly isAway?: true;
  /** @internal A gap that a dropped page has named holds its number, and no read goes for it alone. */
  readonly isGap?: true;
  /** @internal Fan-out's own entry for a gap, which came live. */
  readonly isEntry?: true;
  readonly pagedAt?: number;
  readonly isGoneOver?: true;
}

interface PageWait {
  readonly store: string;
  readonly until: number;
  readonly read: number;
  readonly page: number;
  readonly saysMore: boolean;
}

export interface Mailbox {
  readonly session: string;
  readonly reads: number;
  readonly tries: ReadonlyMap<number, number>;
  readonly readsFrom: number;
  /** @internal The reads that were out when a live copy came over a number in doubt. What their pages bring is still for the host. */
  readonly doubted: ReadonlySet<number>;
  readonly endedFrom: number;
  readonly pagedFrom: number;
  readonly store?: string;
  readonly storeFrom: number;
  readonly leftStores: ReadonlyMap<string, readonly Passed[]>;
  readonly otherStores?: ReadonlyMap<string, number>;
  readonly reading: "none" | "stands" | "again";
  readonly number: Spot;
  readonly passed: readonly Passed[];
  readonly lastHandled: ReadonlyMap<string, SessionCopyId>;
  readonly identities: ReadonlyMap<
    string,
    {
      readonly numbers: ReadonlyMap<string, bigint>;
      readonly completed?: "host" | "library" | "before";
    }
  >;
  readonly dropped: readonly Dropped[];
  readonly savedGaps: readonly SessionGapId[];
  readonly confirmedGaps: readonly SessionGapId[];
  readonly namedGaps: readonly SessionGapId[];
  readonly reach: bigint;
  readonly hasMore: boolean;
  readonly waits: readonly PageWait[];
  readonly pages: number;
  readonly answered?: Spot;
  readonly sentPlace?: bigint;
  readonly isReadOwed?: true;
  readonly hasNumberAhead?: true;
}

export interface LiveGate {
  readonly firstList: SessionListBase | undefined;
  readonly now: number;
  readonly isFree: boolean;
  readonly isKnown: boolean;
  readonly hasWaiting: boolean;
}

export type ReadReason =
  | "from-place"
  | "mailbox"
  | "dropped"
  | "gaps"
  | "recovery"
  | "page"
  | "reach"
  | "given-again";

export interface ReadCall extends Omit<SessionMailRequest, "request_id"> {
  readonly why: ReadReason;
  readonly moment: number;
  readonly isFirst?: true;
  /** @internal It goes for the gaps of a full record while a sign-in is owed, so an ordinary page that answers it counts for nothing. */
  readonly isBeforeSignIn?: true;
}

export interface ReceiptCall {
  readonly mailbox_id: string;
  readonly gaps: readonly SessionGapId[];
  readonly shown?: bigint;
  readonly named?: readonly string[];
}

export interface Unfinished {
  readonly store: string;
  readonly spot: Spot;
}

interface InRow extends Unfinished {
  readonly id: string;
}

export const TRY_MS = 120_000;
const higher = (a: bigint, b = 0n): bigint => (a > b ? a : b);
const isOnItsWay = (at: number, now: number): boolean => now - at < TRY_MS;

export function newMailbox(session: string): Mailbox {
  return {
    session,
    reads: 0,
    tries: new Map(),
    readsFrom: 0,
    doubted: new Set(),
    endedFrom: 0,
    pagedFrom: 0,
    storeFrom: 0,
    pages: 0,
    leftStores: new Map(),
    reading: "none",
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    passed: [],
    lastHandled: new Map(),
    identities: new Map(),
    dropped: [],
    savedGaps: [],
    confirmedGaps: [],
    namedGaps: [],
    reach: 0n,
    hasMore: false,
    waits: [],
  };
}

const lastCopy = ({ passed }: Mailbox): bigint | undefined =>
  passed.filter(({ message_id }) => message_id !== undefined).at(-1)?.seq;

/** @internal A place whose receipt has had no answer counts as not sent on the next connection. */
export function cut({ sentPlace, ...state }: Mailbox): Mailbox {
  return {
    ...state,
    reading: "none",
    tries: new Map(),
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    reach: higher(reachOf(state), lastCopy(state)),
  };
}

const endReads = ({ reads }: Mailbox): Pick<Mailbox, "readsFrom" | "endedFrom"> => ({
  readsFrom: reads,
  endedFrom: reads,
});

export function outdateReads(state: Mailbox): Mailbox {
  return { ...state, ...endReads(state), doubted: new Set(), isReadOwed: true };
}

export function reread(state: Mailbox): Mailbox {
  return {
    ...state,
    reading: state.reading === "none" ? "none" : "again",
    readsFrom: state.reads,
    doubted: new Set(),
    reach: higher(higher(state.reach, state.number.seq), lastCopy(state)),
  };
}

const waitsOf = (state: Mailbox, store: string): readonly PageWait[] =>
  state.waits.filter((wait) => wait.store === store);

export function otherMailbox(state: Mailbox, store: string): Mailbox {
  if (state.store === store) return state;
  if (state.store === undefined) {
    return { ...state, store, storeFrom: state.reads, waits: waitsOf(state, store) };
  }
  return state.leftStores.has(store) ? hearOther(state, store) : move(state, store);
}

/** @internal The answer to a call that went out after `pages` pages names the present mailbox. */
export function endWait(state: Mailbox, store: string, pages: number): Mailbox {
  return {
    ...state,
    waits: state.waits.filter((wait) => wait.store === store || pages < wait.page),
  };
}

function hearOther(state: Mailbox, name: string): Mailbox {
  return { ...state, otherStores: new Map(state.otherStores).set(name, state.reads) };
}

function unanswered(
  words: Mailbox["otherStores"],
  store: string,
  moment = 0
): Pick<Mailbox, "otherStores"> {
  const open = [...(words ?? [])].filter(([name, since]) => name !== store && moment <= since);
  return open.length === 0 ? {} : { otherStores: new Map(open) };
}

function move(state: Mailbox, store: string): Mailbox {
  const leftStores = new Map(state.leftStores);
  if (state.store !== undefined)
    leftStores.set(
      state.store,
      state.passed.filter((one) => isUnfinished(state, one))
    );
  leftStores.delete(store);
  const { answered, sentPlace, otherStores, ...rest } = state;
  return {
    ...rest,
    store,
    storeFrom: state.reads,
    leftStores,
    reading: "none",
    ...endReads(state),
    doubted: new Set(),
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    passed: state.leftStores.get(store) ?? [],
    lastHandled: newestHandled(state),
    waits: waitsOf(state, store),
    reach: 0n,
    ...unanswered(otherStores, store),
  };
}

export const pageWait = ({ waits }: Mailbox): number | undefined =>
  waits.length === 0 ? undefined : Math.max(...waits.map(({ until }) => until));

export const isWaiting = (state: Mailbox, now: number): boolean => now < (pageWait(state) ?? now);

/** @internal A page that names a wait leaves a read to do in any case. This says whether that read has anything to bring. */
export const hasMoreToRead = (state: Mailbox): boolean =>
  state.waits.some(({ saysMore }) => saysMore) ||
  state.isReadOwed === true ||
  passedOver(state).length > 0 ||
  reachOf(state) > (state.passed.at(-1)?.seq ?? 0n);

export function hearReach(state: Mailbox, store: string, seq: bigint): Mailbox {
  return state.store === store && seq > state.reach && seq > state.number.seq
    ? { ...state, reach: seq }
    : state;
}

export function isNext(
  state: Mailbox,
  live: SessionLiveCopy | { readonly mailbox_id: string; readonly copy: { readonly seq: bigint } },
  gate: LiveGate
): {
  readonly state: Mailbox;
  readonly kind: "give" | "known" | "read" | "mailbox";
} {
  const { copy, mailbox_id: store } = live;
  const observed = drop(state, store, [copy]);
  if (state.store === undefined)
    return { state: hearReach(otherMailbox(observed, store), store, copy.seq), kind: "read" };
  if (state.store !== store) {
    const next = otherMailbox(observed, store);
    return { state: next, kind: next.store === state.store ? "read" : "mailbox" };
  }
  const heard = hearReach(observed, store, copy.seq);
  if (!("log_id" in copy)) return { state: heard, kind: "read" };
  if (
    (copy.kind === "unreadable" && copy.word === undefined) ||
    state.reading !== "stands" ||
    gate.firstList === undefined ||
    copy.log_id !== gate.firstList.log_id ||
    copy.list_seq === undefined ||
    copy.list_seq < gate.firstList.list_seq ||
    copy.before !== state.number.seq ||
    state.hasMore ||
    isWaiting(state, gate.now) ||
    gate.hasWaiting ||
    !gate.isFree
  )
    return { state: heard, kind: "read" };
  const next = {
    ...heard,
    dropped: heard.dropped.filter(({ id, seq }) => id !== copy.message_id || seq !== copy.seq),
    reach: heard.reach > copy.seq ? heard.reach : 0n,
    number: spotOf(copy),
    passed: pass(state, state.passed, [copy], copy, state.reads),
  };
  return {
    kind: gate.isKnown || isComplete(state, copy.message_id) ? "known" : "give",
    state: goesOverOther(state, store, copy)
      ? doubtReads(drop(next, store, [{ seq: copy.seq }]))
      : next,
  };
}

function doubtReads(state: Mailbox): Mailbox {
  const isDoubted = (read: number): boolean => read > state.readsFrom || state.doubted.has(read);
  const doubted = new Set([...state.tries.keys()].filter(isDoubted));
  return { ...state, readsFrom: state.reads, doubted };
}

const isOfGap = ({ isEntry, isGap }: Dropped): boolean => isEntry === true || isGap === true;

/** @internal The mailbox has gone back: this copy goes over a number under which another message is known, or a copy that could not be read.
 * Only a read that goes out after the copy can show whose number it is. */
function goesOverOther(
  { dropped, identities, number, passed }: Mailbox,
  store: string,
  { message_id: id, seq }: Pick<SessionCopyId, "message_id" | "seq">
): boolean {
  const isOver = (other: string | undefined, at = 0n): boolean =>
    other !== id && number.seq < at && at <= seq;
  return (
    dropped.some((one) => one.store === store && !isOfGap(one) && isOver(one.id, one.seq)) ||
    passed.some((one) => one.message_id !== undefined && isOver(one.message_id, one.seq)) ||
    [...identities].some(([other, { numbers }]) => isOver(other, numbers.get(store)))
  );
}

function hear(
  state: Mailbox,
  store: string,
  copies: readonly Pick<SessionCopyId, "message_id" | "seq">[]
): Mailbox {
  let identities = state.identities;
  for (const { message_id: id, seq } of copies) {
    const known = identities.get(id);
    if (seq <= (known?.numbers.get(store) ?? -1n)) continue;
    const numbers = new Map(known?.numbers);
    numbers.set(store, seq);
    identities = new Map(identities).set(id, { ...known, numbers });
  }
  return { ...state, identities };
}

function drop(
  state: Mailbox,
  store: string,
  copies: readonly {
    readonly message_id?: string;
    readonly kind?: string;
    readonly seq: bigint;
    readonly isGap?: true;
  }[]
): Mailbox {
  const isAway = state.store !== undefined && state.store !== store;
  const isDone = (id: string | undefined): boolean => id !== undefined && isComplete(state, id);
  const words = copies
    .filter(({ message_id: id, seq }) => !isDone(id) || isOverOther(state, store, id, seq))
    .map(({ message_id: id, kind, seq, isGap }) => ({
      ...(id === undefined || isDone(id) ? {} : { id }),
      ...(isGap === undefined ? {} : { isGap }),
      ...(kind === "gap" ? { isEntry: true as const } : {}),
      store,
      seq,
      since: state.reads,
      ...(isAway ? { isAway } : {}),
    }));
  const isAgain = (one: Dropped): boolean =>
    words.some(({ id, seq }) => one.store === store && one.id === id && one.seq === seq);
  return {
    ...hear(
      state,
      store,
      copies.flatMap(({ message_id, seq }) =>
        message_id === undefined ? [] : [{ message_id, seq }]
      )
    ),
    dropped: [...state.dropped.filter((one) => !isAgain(one)), ...words],
  };
}

const isPassed = ({ passed }: Mailbox, id: string | undefined): boolean =>
  id !== undefined && passed.some(({ message_id }) => message_id === id);

function goOver(
  state: Mailbox,
  read: ReadCall,
  page: SessionMailPage,
  open: ReadonlySet<string>
): Mailbox {
  const through = page.through.get(state.session)?.seq ?? -1n;
  const from = read.after.get(state.session) ?? -1n;
  const isGoneOver = ({ store, seq, since }: Dropped): boolean =>
    store === page.mailbox_id && since < read.moment && from < seq && seq <= through;
  const isOver = ({ id, store, seq, since }: Dropped): boolean =>
    store === page.mailbox_id &&
    !(id !== undefined && open.has(id) && isPassed(state, id)) &&
    (page.copies.some(({ message_id }) => message_id === id) ||
      (since < read.moment && seq <= through));
  const isAnswered = ({ store, since, isAway, isGap }: Dropped): boolean =>
    (isAway ?? isGap) === true && store === page.mailbox_id && since < read.moment;
  return {
    ...state,
    dropped: state.dropped
      .filter((one) => !isOver(one))
      .map((one) => (isAnswered(one) ? { ...one, pagedAt: state.pages } : one))
      .map((one) => (isGoneOver(one) ? { ...one, isGoneOver: true } : one)),
  };
}

/** @internal A refused message holds no number that a page has gone over since, and none that a page gave to another entry of the
 * log: what that page has shown there counts. */
export const leavePassedNumbers = (
  state: Mailbox,
  isRefused: (id: string) => boolean
): Mailbox => ({
  ...state,
  dropped: state.dropped.filter(
    ({ id, isGoneOver }) => !(isGoneOver && id !== undefined && isRefused(id))
  ),
  passed: state.passed.map((one) =>
    one.entry !== undefined && one.message_id !== undefined && isRefused(one.message_id)
      ? placeOf(one)
      : one
  ),
});

function lowestDropped({ store, dropped }: Mailbox): bigint | undefined {
  return dropped
    .filter((one) => one.store === store)
    .reduce<bigint | undefined>(
      (lowest, { seq }) => (reaches(seq, lowest) ? lowest : seq),
      undefined
    );
}

const reaches = (seq: bigint, lowest: bigint | undefined): boolean =>
  lowest !== undefined && seq >= lowest;

const passedOver = (state: Mailbox): readonly Dropped[] =>
  state.dropped.filter(
    ({ id, store, seq }) =>
      store === state.store &&
      seq <= state.number.seq &&
      (!isPassed(state, id) || isOverOther(state, store, id, seq))
  );

const reachOf = (state: Mailbox): bigint =>
  passedOver(state).reduce(
    (highest, { seq, isAway, isGap }) => (isAway || isGap ? highest : higher(seq, highest)),
    state.reach
  );

export function lacksDropped(state: Mailbox, pages: number): boolean {
  return state.dropped.some(
    ({ id, store, seq, pagedAt = Infinity }) =>
      store === state.store && pages < pagedAt && !(isPassed(state, id) && seq <= state.number.seq)
  );
}

/** @internal More is known than the present reading has shown, or the service has said so. */
export const isReadingBehind = (state: Mailbox): boolean =>
  state.hasMore || reachOf(state) > state.number.seq || passedOver(state).length > 0;

/** @internal The present reading has not come to the number of a message that is finished. */
export const isFinishedAhead = ({ identities, number, store = "" }: Mailbox): boolean =>
  [...identities.values()].some(
    ({ completed, numbers }) => completed !== undefined && (numbers.get(store) ?? 0n) > number.seq
  );

function reasonToStartOver(state: Mailbox): ReadReason | undefined {
  if (state.reading !== "stands") return "from-place";
  if (state.otherStores !== undefined) return "mailbox";
  return passedOver(state).length > 0 ? "dropped" : undefined;
}

function reasonToReadOn(
  state: Mailbox,
  { gaps, givenAgain }: Pick<ReadWish, "gaps" | "givenAgain">
): ReadReason | undefined {
  if (gaps) return "gaps";
  if (state.isReadOwed) return "recovery";
  if (state.hasMore) return "page";
  const isAhead =
    state.hasNumberAhead &&
    state.dropped.some(
      ({ store, seq, isGap }) => store === state.store && seq > state.number.seq && !isGap
    );
  if (isAhead || state.reach > state.number.seq) return "reach";
  return givenAgain ? "given-again" : undefined;
}

export interface ReadWish {
  readonly now: number;
  readonly isFree: boolean;
  readonly hasWaiting?: boolean;
  readonly listDue?: boolean;
  readonly until?: number | undefined;
  readonly gaps?: boolean;
  readonly givenAgain?: boolean;
  /** @internal Another mailbox comes first and is being read, so a mailbox without a reading asks for no read before the host has room. */
  readonly isBehind?: boolean;
}

export function whyRead(state: Mailbox, options: ReadWish): ReadReason | undefined {
  const canWait = !state.isReadOwed && state.otherStores === undefined;
  if (options.listDue || (canWait && options.now < (options.until ?? 0))) return undefined;
  if (isWaiting(state, options.now)) return undefined;
  const fromPlace = reasonToStartOver(state);
  const isOnward = fromPlace === undefined || options.isBehind === true;
  if (isOnward && !state.isReadOwed && (!options.isFree || options.hasWaiting)) return undefined;
  return fromPlace ?? reasonToReadOn(state, options);
}

export function readCall(state: Mailbox, why: ReadReason): ReadCall {
  const checkingStore = state.otherStores !== undefined;
  const fromPlace = reasonToStartOver(state);
  const reach = reachOf(state);
  return {
    why,
    moment: state.reads + 1,
    ...(state.store === undefined ? { isFirst: true } : {}),
    ...(!checkingStore && (!fromPlace || reach > 0n) ? { mailbox_id: state.store } : {}),
    after: new Map(fromPlace ? [] : [[state.session, state.number.seq]]),
    ...(!checkingStore && reach > 0n ? { reach } : {}),
  };
}

export function readSent(state: Mailbox, call: ReadCall, now: number): Mailbox {
  const tries = new Map([...state.tries].filter(([, at]) => isOnItsWay(at, now)));
  tries.set(call.moment, now);
  return { ...state, reads: call.moment, tries };
}

export function isReadHeard(state: Mailbox, call: ReadCall, now: number): boolean {
  const at = state.tries.get(call.moment);
  return at !== undefined && isOnItsWay(at, now);
}

export function giveUpRead(state: Mailbox, call: ReadCall): Mailbox {
  const tries = new Map(state.tries);
  tries.delete(call.moment);
  return { ...state, tries };
}

export function pageShown<Receipt extends ReceiptCall>(
  state: Mailbox,
  receipt: Receipt,
  read: ReadCall,
  page: SessionMailPage
): Receipt {
  const { session } = state;
  const shownGaps = new Set([...(receipt.named ?? []), ...page.gaps.map(({ gap_id }) => gap_id)]);
  const named = receipt.gaps.map(({ gap_id }) => gap_id).filter((id) => shownGaps.has(id));
  const lower =
    read.after.has(session) || receipt.mailbox_id !== page.mailbox_id
      ? undefined
      : shownPlace(page, session);
  const shown =
    lower === undefined || (receipt.shown !== undefined && receipt.shown <= lower)
      ? receipt.shown
      : lower;
  return { ...receipt, shown, named };
}

function shownPlace(page: SessionMailPage, session: string): bigint | undefined {
  const through = page.through.get(session)?.seq;
  if (through === undefined) return undefined;
  return page.copies.reduce((lowest, { seq }) => (seq <= lowest ? seq - 1n : lowest), through);
}

export const isBelowRead = (
  { after }: ReadCall,
  { session, seq }: Pick<SessionCopyId, "session" | "seq">
): boolean => seq <= (after.get(session) ?? -1n);

export function takePage(
  state: Mailbox,
  after: ReadCall,
  answer: SessionMailPage,
  keep: ReadonlySet<string>,
  now: number,
  random: () => number,
  isFurtherElsewhere = false
): {
  readonly kind: "page" | "doubted" | "stale" | "unreadable";
  readonly state: Mailbox;
  readonly gaps: readonly SessionMailPageGap[];
  readonly copies: readonly SessionMailCopy[];
  readonly isPastGaps?: boolean;
} {
  if (!isReadHeard(state, after, now)) return { kind: "stale", state, gaps: [], copies: [] };
  const page = { ...answer, copies: answer.copies.filter((copy) => !isBelowRead(after, copy)) };
  const ended = { ...giveUpRead(state, after), pages: state.pages + 1 };
  const through = page.through.get(state.session);
  const from = after.after.get(state.session);
  const isShort =
    page.retry_after_ms === undefined && through !== undefined && through.seq < (after.reach ?? 0n);
  const goesOn = page.more || isShort;
  const isOfOther = after.mailbox_id !== undefined && after.mailbox_id !== page.mailbox_id;
  if (page.gaps_full && !isOfOther) {
    const next = heldBack(renewGaps(ended, page), after, page, now, random);
    return {
      kind: "page",
      state: { ...next, ...endReads(state), hasMore: true },
      gaps: newGaps(next, page),
      copies: [],
      isPastGaps: false,
    };
  }
  const goesFurther = isFurtherElsewhere || (through !== undefined && through.seq > (from ?? -1n));
  const isNamed = through !== undefined || page.retry_after_ms !== undefined;
  if (isOfOther || (!goesFurther && (goesOn || !isNamed)))
    return { kind: "unreadable", state: ended, gaps: [], copies: [] };
  const isOther = state.store !== undefined && state.store !== page.mailbox_id;
  const isLate =
    after.isBeforeSignIn === true ||
    after.moment <= state.readsFrom ||
    (isOther && after.isFirst === true);
  if (isLate) {
    const isDoubted = !isOther && state.doubted.has(after.moment);
    const copies = isDoubted ? freshCopies(ended, page, keep) : [];
    const words = page.copies.map((copy) => (copies.includes(copy) ? { seq: copy.seq } : copy));
    const lost = newGaps(renewGaps(ended, page), page).flatMap(
      ({ session, gap_id, mailbox_id, last_lost: seq }) =>
        session === state.session &&
        !keep.has(gap_id) &&
        mailbox_id === page.mailbox_id &&
        seq !== undefined &&
        !isBelowRead(after, { session, seq })
          ? [{ seq, isGap: true as const }]
          : []
    );
    const lowered = lowerAnswered(ended, after, page);
    let next = drop(withCopies(lowered, page.mailbox_id, copies), page.mailbox_id, [
      ...words,
      ...lost,
    ]);
    if (isOther && !state.leftStores.has(page.mailbox_id)) next = hearOther(next, page.mailbox_id);
    const top = page.copies.reduce((highest, { seq }) => higher(seq, highest), through?.seq ?? 0n);
    next = hearReach(next, page.mailbox_id, top);
    return {
      kind: isDoubted ? "doubted" : "stale",
      state: heldBack(renewGaps(next, page), after, page, now, random),
      gaps: [],
      copies,
    };
  }
  let current = ended;
  if (isOther) current = move(ended, page.mailbox_id);
  else if (page.through.size > 0) current = otherMailbox(ended, page.mailbox_id);
  if (current.store !== state.store) current = { ...current, storeFrom: after.moment };
  current = heldBack(renewGaps(current, page), after, page, now, random);
  const hasMore = page.more || page.retry_after_ms !== undefined;
  if (through === undefined) {
    return {
      kind: "page",
      state: {
        ...(page.through.size > 0 ? behindOthers(current, after, page) : current),
        ...endReads(state),
        pagedFrom: state.reads,
        hasMore,
      },
      gaps: newGaps(current, page),
      copies: [],
    };
  }
  current = lowerAnswered(current, after, page);
  const number = from === undefined || through.seq >= current.number.seq ? through : current.number;
  const reach = higher(current.reach, current.number.seq);
  const { otherStores, isReadOwed, hasNumberAhead, ...reading } = hear(
    goOver(current, after, page, keep),
    page.mailbox_id,
    page.copies
  );
  const isAhead = reading.dropped.some(
    ({ store, seq, since }) =>
      store === page.mailbox_id && since >= after.moment && seq > number.seq
  );
  const next: Mailbox = {
    ...reading,
    ...unanswered(otherStores, page.mailbox_id, after.moment),
    ...endReads(state),
    pagedFrom: state.reads,
    number,
    reading: "stands",
    reach: number.seq >= reach ? 0n : reach,
    passed: pass(
      current,
      from === undefined
        ? current.passed.flatMap((one) => {
            if (!isUnfinished(current, one)) return [one];
            return keep.has(one.message_id ?? "") ? [{ ...one, isEarlier: true as const }] : [];
          })
        : current.passed,
      page.copies,
      through
    ),
    lastHandled: newestHandled(current),
    hasMore,
    ...(isAhead ? { hasNumberAhead: true } : {}),
  };
  const shared = page.copies.flatMap(({ message_id: id, seq }) =>
    current.passed.some(
      (one) => one.seq === seq && one.message_id !== id && (one.since ?? -1) >= after.moment
    )
      ? [{ seq }]
      : []
  );
  return {
    kind: "page",
    state: retire(drop(next, page.mailbox_id, shared), now),
    copies: freshCopies(current, page, keep),
    gaps: newGaps(current, page),
    isPastGaps:
      page.copies.some(({ session }) => session === state.session) ||
      (from !== undefined && through.seq > from) ||
      !(hasMore || isShort),
  };
}

/** @internal A page names other mailboxes and not this one, so this one is read again from its place once it is named. */
function behindOthers(state: Mailbox, read: ReadCall, page: SessionMailPage): Mailbox {
  const { isReadOwed, otherStores, ...rest } = reread(state);
  return { ...rest, ...unanswered(otherStores, page.mailbox_id, read.moment) };
}

function freshCopies(
  { identities }: Mailbox,
  { copies }: SessionMailPage,
  keep: ReadonlySet<string>
): readonly SessionMailCopy[] {
  const known = new Set([
    ...keep,
    ...[...identities].filter(([, { completed }]) => completed !== undefined).map(([id]) => id),
  ]);
  return copies.filter(({ message_id: id }) => {
    const isFresh = !known.has(id);
    known.add(id);
    return isFresh;
  });
}

/** @internal The copies of a page that settles no number. Each holds the place as long as it is not finished, where no other message is known
 * under its number. */
function withCopies(state: Mailbox, store: string, copies: readonly SessionMailCopy[]): Mailbox {
  const known = new Set(state.passed.map(({ seq }) => seq));
  const added = copies
    .filter(({ seq }) => !known.has(seq))
    .map((copy) => ({ ...identity(copy), isEarlier: true as const }));
  return {
    ...hear(state, store, copies),
    passed: [...state.passed, ...added].sort((a, b) => (a.seq < b.seq ? -1 : 1)),
  };
}

function lowerAnswered(state: Mailbox, read: ReadCall, page: SessionMailPage): Mailbox {
  if (
    read.after.has(state.session) ||
    state.store !== page.mailbox_id ||
    state.answered === undefined
  )
    return state;
  const shown = shownPlace(page, state.session);
  if (shown === undefined || shown >= state.answered.seq) return state;
  const { answered, ...rest } = state;
  return rest;
}

/** @internal A message that is not finished keeps its number until a page shows another message there. */
function pass(
  state: Mailbox,
  before: readonly Passed[],
  copies: readonly SessionMailCopy[],
  through: Spot,
  since?: number
): readonly Passed[] {
  const passed = new Map(before.map((one) => [one.seq, one]));
  const known: Passed = passed.get(through.seq) ?? spotOf(through);
  const { entry: _entry, ...there } = known;
  const isOther = there.log_id === through.log_id && there.log_seq !== through.log_seq;
  if (!isOther) passed.set(through.seq, { ...there, ...spotOf(through) });
  else if (isUnfinished(state, there))
    passed.set(through.seq, { ...there, entry: through.log_seq });
  else passed.set(through.seq, spotOf(through));
  for (const copy of copies)
    passed.set(copy.seq, { ...identity(copy), ...(since === undefined ? {} : { since }) });
  return [...passed.values()].sort((a, b) => (a.seq < b.seq ? -1 : 1));
}

function newGaps(state: Mailbox, page: SessionMailPage): readonly SessionMailPageGap[] {
  return page.gaps.filter((gap) => !isAmong(state.savedGaps, gap));
}

function renewGaps(state: Mailbox, page: SessionMailPage): Mailbox {
  return state.confirmedGaps.filter((gap) => isAmong(page.gaps, gap)).reduce(saveGap, state);
}

function heldBack(
  state: Mailbox,
  read: ReadCall,
  page: SessionMailPage,
  now: number,
  random: () => number
): Mailbox {
  const { mailbox_id: store, retry_after_ms: ms } = page;
  const isNews = read.moment > state.storeFrom;
  if (state.store !== undefined && store !== state.store && !isNews) return state;
  const next = store === state.store && isNews ? { ...state, storeFrom: read.moment } : state;
  const [first] = next.waits;
  const isOfStore = first?.store === store;
  if (first !== undefined && !isOfStore && next.waits.some((wait) => read.moment < wait.read))
    return next;
  if (ms === undefined) return isOfStore ? next : { ...next, waits: [] };
  const { until } = pause(ms, now, random);
  const longer = isOfStore ? next.waits.filter((wait) => wait.until > until) : [];
  const saysMore = page.more || page.gaps_full === true;
  const wait = { store, until, read: read.moment, page: state.pages, saysMore };
  return { ...next, waits: [...longer, wait] };
}

export function complete(state: Mailbox, id: string, byHost: boolean): Mailbox {
  const identities = new Map(state.identities);
  identities.set(id, {
    numbers: state.identities.get(id)?.numbers ?? new Map(),
    completed: byHost ? "host" : "library",
  });
  return { ...state, identities, dropped: finishedIn(state, id) };
}

/** @internal What was dropped, without what stands there for this message, or for the one copy of it with the number `at`. */
const finishedIn = (state: Mailbox, id: string, at?: bigint): readonly Dropped[] =>
  state.dropped.flatMap((one) => {
    const { id: of, ...mark } = one;
    if (of !== id || (at !== undefined && mark.seq !== at)) return [one];
    return isOverOther(state, mark.store, id, mark.seq) ? [mark] : [];
  });

/** @internal This one copy is not for the session. Its number holds nothing any more, and the message stays open in each other
 * mailbox that has it, or that brings it later. */
export function settleCopy(state: Mailbox, id: string, seq: bigint): Mailbox {
  const passed = state.passed.map((one): Passed => {
    if (one.message_id !== id || one.seq !== seq) return one;
    const { message_id: _id, session: _session, ...spot } = one;
    return spot;
  });
  return { ...state, passed, dropped: finishedIn(state, id, seq) };
}

/** @internal Another message is known under this number, so a word on a finished one holds the number all the same. */
const isOverOther = (state: Mailbox, store: string, id: string | undefined, seq: bigint): boolean =>
  state.store === store &&
  state.passed.some(
    (one) => one.seq === seq && one.message_id !== undefined && one.message_id !== id
  );

/** @internal A receipt names the message that the host has handled last, also where another one has its number by then. */
export function completeByHost(state: Mailbox, copy: SessionCopyId): Mailbox {
  const next = complete(state, copy.message_id, true);
  return { ...next, lastHandled: newestHandled(next, [identity(copy)]) };
}

export function bring(state: Mailbox, ids: readonly string[]): Mailbox {
  const identities = new Map(state.identities);
  for (const id of ids)
    identities.set(id, { numbers: new Map(), completed: "before", ...identities.get(id) });
  return { ...state, identities };
}

export function isComplete(state: Mailbox, id: string): boolean {
  return state.identities.get(id)?.completed !== undefined;
}

/** @internal Whether the present reading has gone over this message, so that only a new one brings it again. */
export function hasPassed({ reading, passed }: Mailbox, id: string): boolean {
  return reading !== "none" && passed.some(({ message_id }) => message_id === id);
}

export function shownAt({ number, passed }: Mailbox, id: string): Spot | undefined {
  const all = passed.filter((one) => one.message_id === id);
  const shown =
    all.filter(({ isEarlier }) => isEarlier !== true).at(-1) ??
    all.filter(({ seq }) => seq <= number.seq).at(-1);
  return shown === undefined ? undefined : spotOf(shown);
}

/** @internal Something else has come under this number of the present mailbox, and no page of a later read has gone over it. */
export const isOfAnother = ({ dropped, store }: Mailbox, id: string, seq: bigint): boolean =>
  dropped.some((one) => one.store === store && one.seq === seq && one.id !== id && !isOfGap(one));

const isUnfinished = (state: Mailbox, { message_id }: Passed): boolean =>
  message_id !== undefined && !isComplete(state, message_id);

export function standingPlace(state: Mailbox): Spot | undefined {
  if (state.reading === "none") return undefined;
  let place: Spot | undefined;
  const dropped = lowestDropped(state);
  for (const one of state.passed) {
    if (reaches(one.seq, dropped)) break;
    if (one.seq > state.number.seq || isUnfinished(state, one)) break;
    place = placeOf(one);
  }
  return place;
}

/** @internal The reading has gone over a message that is not finished and that nobody holds, so only a new reading brings it. */
export const hasLeftOut = (state: Mailbox, isHeld: (id: string) => boolean): boolean =>
  state.reading === "stands" &&
  state.passed.some(
    (one) => one.message_id !== undefined && isUnfinished(state, one) && !isHeld(one.message_id)
  );

export function place(state: Mailbox): Spot | undefined {
  const at = standingPlace(state);
  return at !== undefined && (state.answered === undefined || at.seq > state.answered.seq)
    ? at
    : undefined;
}

export function sendPlace(state: Mailbox, spot: Spot | undefined): Mailbox {
  return spot === undefined ? state : { ...state, sentPlace: higher(spot.seq, state.sentPlace) };
}

export function isPlaceNew(state: Mailbox): boolean {
  const owed = place(state);
  return owed !== undefined && (state.sentPlace === undefined || owed.seq > state.sentPlace);
}

export function handled(state: Mailbox, log = ""): SessionCopyId | null {
  const newest = newestHandled(state);
  return newest.get(log) ?? [...newest.values()].at(-1) ?? null;
}

function newestHandled(
  state: Mailbox,
  copies: readonly Passed[] = [...[...state.leftStores.values()].flat(), ...state.passed]
): ReadonlyMap<string, SessionCopyId> {
  const newest = new Map(state.lastHandled);
  for (const copy of copies)
    if (
      copy.message_id !== undefined &&
      state.identities.get(copy.message_id)?.completed === "host" &&
      copy.log_seq > (newest.get(copy.log_id)?.log_seq ?? -1n)
    )
      newest.set(copy.log_id, copy);
  return newest;
}

/** @internal The mailbox has gone back, and another message that the library knows at this number holds the place there. */
const isReplaced = ({ passed }: Mailbox, { id, spot }: InRow): boolean =>
  passed.some(
    ({ message_id, seq }) => seq === spot.seq && message_id !== undefined && message_id !== id
  );

export function isSafe(
  state: Mailbox,
  row: readonly InRow[],
  refusals: ReadonlyMap<string, Unfinished>,
  candidate: Spot | undefined
): boolean {
  if (state.reading === "none") return false;
  if (candidate === undefined) return true;
  if (candidate.seq > state.number.seq) return false;
  const passed = state.passed.find(({ seq }) => seq === candidate.seq);
  const own = passed && placeOf(passed);
  if (own?.log_seq !== candidate.log_seq || own.log_id !== candidate.log_id) return false;
  if (reaches(candidate.seq, lowestDropped(state))) return false;
  if (state.passed.some((one) => one.seq <= candidate.seq && isUnfinished(state, one)))
    return false;
  const answered = state.answered?.seq ?? -1n;
  for (const open of row)
    if (
      open.store === state.store &&
      open.spot.seq > answered &&
      open.spot.seq <= candidate.seq &&
      !isReplaced(state, open)
    )
      return false;
  for (const unfinished of refusals.values())
    if (unfinished.store === state.store && unfinished.spot.seq <= candidate.seq) return false;
  return true;
}

const isAmong = (gaps: readonly SessionGapId[], { gap_id }: SessionGapId): boolean =>
  gaps.some((gap) => gap.gap_id === gap_id);

function withGap(gaps: readonly SessionGapId[], gap: SessionGapId): readonly SessionGapId[] {
  return isAmong(gaps, gap) ? gaps : [...gaps, { session: gap.session, gap_id: gap.gap_id }];
}

export function saveGap(state: Mailbox, gap: SessionGapId): Mailbox {
  return { ...state, savedGaps: withGap(state.savedGaps, gap) };
}

export function nameGaps(state: Mailbox, gaps: readonly SessionGapId[]): Mailbox {
  return { ...state, namedGaps: gaps.reduce(withGap, state.namedGaps) };
}

export const isGapNew = ({ namedGaps }: Mailbox, gap: SessionGapId): boolean =>
  !isAmong(namedGaps, gap);

export const hasSavedGap = ({ savedGaps, confirmedGaps }: Mailbox, gap: SessionGapId): boolean =>
  isAmong(savedGaps, gap) || isAmong(confirmedGaps, gap);

export function confirmGaps(state: Mailbox, receipt: ReceiptCall): Mailbox {
  const confirmed = receipt.gaps.filter(({ gap_id }) => receipt.named?.includes(gap_id) !== true);
  return {
    ...state,
    savedGaps: state.savedGaps.filter((gap) => !isAmong(confirmed, gap)),
    confirmedGaps: confirmed.reduce(withGap, state.confirmedGaps),
  };
}

export function acknowledge(
  state: Mailbox,
  receipt: ReceiptCall,
  answered: Spot,
  now: number
): Mailbox {
  if (receipt.mailbox_id !== state.store) return state;
  const next = confirmGaps(state, receipt);
  const isShownLower = receipt.shown !== undefined && receipt.shown < answered.seq;
  return retire(isShownLower ? next : { ...next, answered }, now);
}

function retire(state: Mailbox, now: number): Mailbox {
  if (
    reasonToStartOver(state) !== undefined ||
    [...state.tries.values()].some((at) => isOnItsWay(at, now))
  )
    return state;
  const own = standingPlace(state);
  const { answered, store } = state;
  if (answered === undefined || own === undefined || store === undefined) return state;
  const settled = own.seq > answered.seq ? answered : own;
  const identities = new Map(state.identities);
  for (const [id, one] of identities) {
    const highest = one.numbers.get(store);
    if (highest === undefined || highest > settled.seq) continue;
    const numbers = new Map(one.numbers);
    numbers.delete(store);
    if (numbers.size === 0 && one.completed !== "library") identities.delete(id);
    else identities.set(id, { ...one, numbers });
  }
  return {
    ...state,
    passed: [
      ...state.passed
        .filter(({ seq }) => seq <= settled.seq)
        .slice(-1)
        .map(spotOf),
      ...state.passed.filter(({ seq }) => seq > settled.seq),
    ],
    lastHandled: newestHandled(state),
    identities,
  };
}

function identity({ session, seq, log_seq, log_id, message_id }: SessionCopyId): SessionCopyId {
  return { session, seq, log_seq, log_id, message_id };
}

/** @internal A receipt names the entry of the log that the service has under the number. */
const placeOf = (one: Passed): Spot => ({ ...spotOf(one), log_seq: one.entry ?? one.log_seq });

function spotOf({ seq, log_seq, log_id }: Spot): Spot {
  return { seq, log_seq, log_id };
}
