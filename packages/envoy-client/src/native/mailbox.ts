export interface Spot {
  readonly seq: bigint;
  readonly log_seq: bigint;
  readonly log_id: string;
}

export interface Copy extends Spot {
  readonly id: string;
}

export interface SessionGap {
  readonly kind: string;
  readonly session: string;
  readonly mailbox_id: string;
  readonly last_lost?: bigint;
  readonly since: number;
}

export interface Mailbox {
  readonly store?: string;
  readonly leftStores: ReadonlySet<string>;
  readonly otherStore?: string;
  readonly reading: "none" | "stands" | "again";
  readonly version: number;
  readonly number: Spot;
  readonly copies: readonly Copy[];
  readonly done: ReadonlyMap<string, { readonly byHost: boolean; readonly highest: bigint }>;
  readonly savedGaps: readonly SessionGap[];
  readonly reach: bigint;
  readonly rest: "none" | "more" | { readonly until: number };
  readonly answered?: Spot;
  readonly confirmedInRead: readonly SessionGap[];
}

export interface LiveCopy extends Copy {
  readonly own: boolean;
  readonly mailbox_id: string;
  readonly before: bigint;
  readonly list_seq: bigint;
  readonly kind: string;
}

export interface LiveGate {
  readonly firstList: { readonly log_id: string; readonly list_seq: bigint } | undefined;
  readonly isFree: boolean;
  readonly isKnown: boolean;
  readonly hasWaiting: boolean;
}

export interface ReadCall {
  readonly version: number;
  readonly store?: string;
  readonly after?: bigint;
  readonly reach?: bigint;
  readonly otherStore?: string;
}

export interface MailPage {
  readonly mailbox_id: string;
  readonly through: Spot | undefined;
  readonly copies: readonly Copy[];
  readonly gaps: readonly SessionGap[];
  readonly more: boolean;
  readonly until?: number;
}

export interface Unfinished {
  readonly store: string;
  readonly spot: Spot;
}

export function newMailbox(): Mailbox {
  return {
    leftStores: new Set(),
    reading: "none",
    version: 0,
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    copies: [],
    done: new Map(),
    savedGaps: [],
    confirmedInRead: [],
    reach: 0n,
    rest: "none",
  };
}

export function cut(state: Mailbox): Mailbox {
  return {
    ...state,
    reading: "none",
    version: state.version + 1,
    number: { seq: 0n, log_seq: 0n, log_id: "" },
    rest: typeof state.rest === "object" ? state.rest : "none",
  };
}

export function reread(state: Mailbox): Mailbox {
  if (state.reading !== "stands") return state;
  return {
    ...state,
    reading: "again",
    version: state.version + 1,
    reach: state.number.seq > state.reach ? state.number.seq : state.reach,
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
    ...newMailbox(),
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
    | LiveCopy
    | {
        readonly own: boolean;
        readonly mailbox_id: string;
        readonly seq: bigint;
        readonly headers: "unreadable";
      },
  gate: LiveGate
): {
  readonly state: Mailbox;
  readonly kind: "give" | "known" | "read" | "list" | "mailbox" | "drop";
} {
  if (!live.own) return { state, kind: "drop" };
  if (state.store !== live.mailbox_id && state.leftStores.has(live.mailbox_id)) {
    return {
      state: state.otherStore === undefined ? { ...state, otherStore: live.mailbox_id } : state,
      kind: "read",
    };
  }
  if (state.store !== live.mailbox_id) {
    if (state.store === undefined) {
      return { state: { ...state, store: live.mailbox_id, reach: live.seq }, kind: "read" };
    }
    return { state: otherMailbox(state, live.mailbox_id), kind: "mailbox" };
  }
  const heard = { ...state, reach: live.seq > state.reach ? live.seq : state.reach };
  if ("headers" in live) return { state: heard, kind: "read" };
  if (gate.firstList !== undefined && live.log_id !== gate.firstList.log_id) {
    return { state: heard, kind: "list" };
  }
  if (
    state.reading !== "stands" ||
    gate.firstList === undefined ||
    live.list_seq < gate.firstList.list_seq ||
    live.before !== state.number.seq ||
    state.rest !== "none" ||
    gate.hasWaiting ||
    !gate.isFree ||
    live.kind === "gap"
  )
    return { state: heard, kind: "read" };
  const done = new Map(state.done);
  const known = done.get(live.id);
  if (known !== undefined && live.seq > known.highest) {
    done.set(live.id, { ...known, highest: live.seq });
  }
  return {
    kind: gate.isKnown || known !== undefined ? "known" : "give",
    state: {
      ...heard,
      reach: heard.reach > live.seq ? heard.reach : 0n,
      number: { seq: live.seq, log_seq: live.log_seq, log_id: live.log_id },
      copies: [
        ...state.copies,
        { id: live.id, seq: live.seq, log_seq: live.log_seq, log_id: live.log_id },
      ],
      done,
    },
  };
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
    ...(checkingStore ? { otherStore: state.otherStore } : {}),
    ...(!checkingStore && state.store !== undefined && (!fromPlace || state.reach > 0n)
      ? { store: state.store }
      : {}),
    ...(!fromPlace ? { after: state.number.seq } : {}),
    ...(!checkingStore && state.reach > 0n ? { reach: state.reach } : {}),
  };
}

export function takePage(
  state: Mailbox,
  after: ReadCall,
  page: MailPage,
  keep: ReadonlySet<string>
): {
  readonly kind: "page" | "stale" | "unreadable";
  readonly state: Mailbox;
  readonly gaps: readonly SessionGap[];
  readonly copies: readonly Copy[];
} {
  if (
    after.version !== state.version ||
    (after.store !== undefined && after.store !== page.mailbox_id)
  ) {
    return { kind: "stale", state, gaps: [], copies: [] };
  }
  if (
    (page.through === undefined && !page.more && page.until === undefined) ||
    (page.more && (page.through === undefined || page.through.seq <= (after.after ?? 0n)))
  )
    return { kind: "unreadable", state, gaps: [], copies: [] };
  if (page.through === undefined) {
    return {
      kind: "page",
      state: { ...state, rest: { until: page.until ?? 0 } },
      gaps: page.gaps.filter((gap) => !state.savedGaps.some((saved) => sameGap(saved, gap))),
      copies: [],
    };
  }
  let current =
    state.store !== undefined && state.store !== page.mailbox_id
      ? move(state, page.mailbox_id)
      : state;
  if (
    after.after === undefined &&
    current.answered !== undefined &&
    page.copies.some(
      (copy) => copy.seq <= (current.answered?.seq ?? 0n) && !current.done.has(copy.id)
    )
  ) {
    const { answered, ...unanswered } = current;
    current = unanswered;
  }
  const number =
    page.through !== undefined &&
    (after.after === undefined || page.through.seq > current.number.seq)
      ? page.through
      : current.number;
  const copies =
    after.after === undefined
      ? current.copies.filter(({ id }) => keep.has(id))
      : [...current.copies];
  const done = new Map(current.done);
  const fresh: Copy[] = [];
  const knownIds = new Set(keep);
  for (const copy of page.copies) {
    const known = done.get(copy.id);
    if (known !== undefined && copy.seq > known.highest)
      done.set(copy.id, { ...known, highest: copy.seq });
    if (current.answered !== undefined && copy.seq <= current.answered.seq) continue;
    if (!knownIds.has(copy.id) && !done.has(copy.id)) {
      fresh.push(copy);
      knownIds.add(copy.id);
    }
    if (!copies.some((old) => old.seq === copy.seq)) copies.push(copy);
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
    confirmedInRead: [],
    rest:
      page.until !== undefined
        ? { until: page.until }
        : page.more
          ? ("more" as const)
          : ("none" as const),
  };
  return {
    kind: "page",
    state: retire(next),
    copies: fresh,
    gaps: page.gaps.filter(
      (gap) =>
        !current.savedGaps.some((saved) => sameGap(saved, gap)) &&
        !current.confirmedInRead.some((saved) => sameGap(saved, gap))
    ),
  };
}

export function complete(state: Mailbox, id: string, byHost: boolean): Mailbox {
  const done = new Map(state.done);
  const before = done.get(id);
  let highest = before?.highest ?? 0n;
  for (const copy of state.copies) if (copy.id === id && copy.seq > highest) highest = copy.seq;
  done.set(id, { byHost: byHost || (before?.byHost ?? false), highest });
  return { ...state, done };
}

export function place(state: Mailbox): Spot | undefined {
  if (state.reading === "none") return undefined;
  let previous: Spot | undefined;
  for (const copy of state.copies) {
    if (copy.seq > state.number.seq) break;
    if (!state.done.has(copy.id)) {
      return previous !== undefined &&
        (state.answered === undefined || previous.seq > state.answered.seq)
        ? previous
        : undefined;
    }
    previous = { seq: copy.seq, log_seq: copy.log_seq, log_id: copy.log_id };
  }
  return state.answered === undefined || state.number.seq > state.answered.seq
    ? state.number
    : undefined;
}

export function handled(state: Mailbox, log: string): Copy | null {
  let highest: Copy | null = null;
  for (const copy of state.copies) {
    if (!state.done.get(copy.id)?.byHost) continue;
    if (
      highest === null ||
      (copy.log_id === highest.log_id ? copy.log_seq > highest.log_seq : copy.log_id === log)
    )
      highest = copy;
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
      : state.copies.find((copy) => copy.seq === candidate.seq);
  if (own === undefined || own.log_seq !== candidate.log_seq || own.log_id !== candidate.log_id)
    return false;
  for (const copy of state.copies)
    if (copy.seq <= candidate.seq && !state.done.has(copy.id)) return false;
  for (const unfinished of row)
    if (unfinished.store === state.store && unfinished.spot.seq <= candidate.seq) return false;
  for (const unfinished of refusals.values())
    if (unfinished.store === state.store && unfinished.spot.seq <= candidate.seq) return false;
  return true;
}

export function saveGap(state: Mailbox, gap: SessionGap): Mailbox {
  return state.savedGaps.some((saved) => sameGap(saved, gap))
    ? state
    : { ...state, savedGaps: [...state.savedGaps, gap] };
}

export function acknowledge(
  state: Mailbox,
  answered: Spot,
  gaps: readonly SessionGap[],
  readOpen: boolean,
  store: string
): Mailbox {
  if (store !== state.store) return state;
  const next = {
    ...state,
    answered:
      state.answered !== undefined && state.answered.seq > answered.seq ? state.answered : answered,
    savedGaps: state.savedGaps.filter((saved) => !gaps.some((gap) => sameGap(saved, gap))),
    confirmedInRead: readOpen ? [...state.confirmedInRead, ...gaps] : [],
  };
  return readOpen ? next : retire(next);
}

function retire(state: Mailbox): Mailbox {
  if (state.answered === undefined) return state;
  const done = new Map(state.done);
  for (const [id, entry] of done)
    if (entry.highest > 0n && entry.highest <= state.answered.seq) done.delete(id);
  return {
    ...state,
    done,
    copies: state.copies.filter((copy) => copy.seq > (state.answered?.seq ?? 0n)),
  };
}

function sameGap(a: SessionGap, b: SessionGap): boolean {
  return (
    a.kind === b.kind &&
    a.session === b.session &&
    a.mailbox_id === b.mailbox_id &&
    a.last_lost === b.last_lost &&
    a.since === b.since
  );
}
