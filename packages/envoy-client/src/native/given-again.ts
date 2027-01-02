import type { SessionGivenCopy, SessionGivenId } from "@legion/contracts/envoy-native";
import type { HostWord } from "./host";
import { type Entry, PUT_OFF_MS } from "./row";
import type { CiWithoutText } from "./session-state";

export type NamedCopy = Pick<SessionGivenCopy, "seq" | "session">;

interface InMemory extends Entry<SessionGivenCopy> {
  readonly ciWithoutText?: CiWithoutText;
  /** @internal The copies of its reference whose text has ended, while another copy is asked for. */
  readonly ended?: readonly NamedCopy[];
}

/** @internal A message that left the memory before it was finished, and the newest call at that moment. */
interface Dropped {
  readonly droppedBy: number;
}

/** @internal What was given again at one time out of one mailbox, as far as pages have brought it and no receipt is answered for it. */
interface Stretch extends Omit<SessionGivenId, "seq"> {
  /** @internal In the order of their numbers. Two of them can name one message. */
  readonly copies: readonly StretchCopy[];
}

interface StretchCopy extends Pick<SessionGivenCopy, "seq" | "log_id" | "log_seq"> {
  readonly pair: string;
  /** @internal This one copy is not for the session, so no word of the host is waited for. */
  readonly isSettled?: true;
}

/** @internal The read that is owed goes out after the call `after`. An older one that is still out can bring once more what receipts
 * have `confirmed` by then, which is the highest number of each stretch. */
interface OwedRead {
  readonly after: number;
  readonly confirmed: ReadonlyMap<string, bigint>;
}

/**
 * @internal Mail that an operator gives again, or that a server brought late. A message counts once for each time at which it was
 * given, so its id and that time together are its key here. Nothing of it touches the row, a place or a refusal of ordinary mail.
 */
export interface GivenAgain {
  readonly unfinished: ReadonlyMap<string, InMemory | Dropped>;
  readonly done: ReadonlySet<string>;
  /** @internal Those of `done` that no answered receipt covers. They outlive their stretches: a restored mailbox brings them again. */
  readonly unconfirmed: ReadonlySet<string>;
  readonly stretches: ReadonlyMap<string, Stretch>;
  /** @internal The call of the newest read whose page was taken. */
  readonly pagedBy: number;
  readonly owed?: OwedRead;
}

export const NONE_GIVEN: GivenAgain = {
  unfinished: new Map(),
  done: new Set(),
  unconfirmed: new Set(),
  stretches: new Map(),
  pagedBy: 0,
};

const pairOf = ({ message_id, given_at }: SessionGivenCopy): string => `${message_id} ${given_at}`;

/** @internal The name of a stretch, in which the numbers of its copies compare. */
export const stretchOf = ({ given_at, session }: Omit<SessionGivenId, "seq">): string =>
  `${given_at} ${session}`;

const isInMemory = (one: InMemory | Dropped): one is InMemory => "place" in one;

export const entriesOf = ({ unfinished }: GivenAgain): readonly InMemory[] =>
  [...unfinished.values()].filter(isInMemory);

const settledIn = (
  stretches: GivenAgain["stretches"],
  copy: SessionGivenCopy
): StretchCopy | undefined =>
  stretches
    .get(stretchOf(copy))
    ?.copies.find(
      ({ isSettled, pair, seq }) => isSettled && seq === copy.seq && pair === pairOf(copy)
    );

/** @internal The page brings a message that the host can be given. */
export const bringsNew = (
  { unfinished, done, stretches }: GivenAgain,
  copies: readonly SessionGivenCopy[]
): boolean =>
  copies.some((copy) => {
    const one = unfinished.get(pairOf(copy));
    const isOver = done.has(pairOf(copy)) || settledIn(stretches, copy) !== undefined;
    return !isOver && (one === undefined || !isInMemory(one));
  });

function change(state: GivenAgain, pair: string, one: InMemory | Dropped): GivenAgain {
  return { ...state, unfinished: new Map(state.unfinished).set(pair, one) };
}

const namedIn = (stretches: GivenAgain["stretches"]): ReadonlySet<string> =>
  new Set([...stretches.values()].flatMap(({ copies }) => copies.map(({ pair }) => pair)));

/** @internal A dropped message that no stretch names any more is not waited for. */
function prune(state: GivenAgain): GivenAgain {
  const named = namedIn(state.stretches);
  const unfinished = [...state.unfinished].filter(
    ([pair, one]) => isInMemory(one) || named.has(pair)
  );
  return { ...state, unfinished: new Map(unfinished) };
}

/** @internal A page names the lowest copies of a stretch. So one that was dropped before its read went out, and that it leaves out
 * below another one, comes no more. */
function withCopies(
  stretch: Stretch,
  brought: ReadonlyMap<bigint, StretchCopy>,
  isOver: (pair: string) => boolean
): Stretch {
  const highest = [...brought.keys()].reduce((top, seq) => (seq > top ? seq : top), 0n);
  const kept = stretch.copies.filter(
    ({ seq, pair }) => !brought.has(seq) && (seq > highest || !isOver(pair))
  );
  const copies = [...kept, ...brought.values()];
  return { ...stretch, copies: copies.sort((one, other) => (one.seq < other.seq ? -1 : 1)) };
}

/** @internal Takes what the page of this call gives again. */
export function takeGiven(
  state: GivenAgain,
  call: number,
  page: readonly SessionGivenCopy[]
): GivenAgain {
  if (call <= state.pagedBy) return state;
  const { owed, ...rest } = state;
  const isOwed = owed !== undefined && call <= owed.after;
  const given = page.filter(
    (copy) => !isOwed || copy.seq > (owed.confirmed.get(stretchOf(copy)) ?? -1n)
  );
  const unfinished = new Map(state.unfinished);
  const brought = new Map<string, Map<bigint, StretchCopy>>();
  const stretches = new Map(state.stretches);
  for (const copy of given) {
    const [pair, name] = [pairOf(copy), stretchOf(copy)];
    const one = unfinished.get(pair);
    const { seq, log_id, log_seq } = copy;
    const settled = settledIn(stretches, copy);
    if (one !== undefined && isInMemory(one)) {
      if (one.place.kind === "open")
        unfinished.set(pair, { ...one, place: { ...one.place, old: false } });
    } else if (!state.done.has(pair) && settled === undefined)
      unfinished.set(pair, { key: pair, item: copy, place: { kind: "waiting" } });
    const inStretch = settled ?? { seq, log_id, log_seq, pair };
    brought.set(name, (brought.get(name) ?? new Map()).set(seq, inStretch));
    if (!stretches.has(name))
      stretches.set(name, { given_at: copy.given_at, session: copy.session, copies: [] });
  }
  const isOver = (pair: string): boolean => {
    const one = unfinished.get(pair);
    return one !== undefined && !isInMemory(one) && one.droppedBy < call;
  };
  for (const [name, seqs] of brought) {
    const stretch = stretches.get(name);
    if (stretch !== undefined) stretches.set(name, withCopies(stretch, seqs, isOver));
  }
  return prune({
    ...rest,
    ...(isOwed ? { owed } : {}),
    unfinished,
    stretches,
    pagedBy: call,
  });
}

/** @internal These copies leave the memory unfinished. What the host has of them stays open. They hold what a receipt can name until
 * a later read brings them again or shows that they come no more. */
export function leaveGiven(
  state: GivenAgain,
  calls: number,
  isLeft: (copy: SessionGivenCopy) => boolean = () => true
): GivenAgain {
  const unfinished = [...state.unfinished].map(([pair, one]) => {
    if (!isInMemory(one) || !isLeft(one.item)) return [pair, one] as const;
    return one.place.kind === "open"
      ? ([pair, { ...one, place: { ...one.place, old: true } }] as const)
      : ([pair, { droppedBy: calls }] as const);
  });
  return { ...state, unfinished: new Map(unfinished) };
}

/** @internal Nothing more comes of what was given again out of the mailboxes of these sessions, and no receipt names it. */
export function endStretches(
  state: GivenAgain,
  calls: number,
  isOver: (session: string) => boolean
): GivenAgain {
  const stretches = new Map([...state.stretches].filter(([, { session }]) => !isOver(session)));
  return prune({
    ...leaveGiven(state, calls, ({ session }) => isOver(session)),
    stretches,
  });
}

/** @internal The first message that the host can be given now, or when one that it has put off comes again. A put-off one holds no
 * other one back. */
export function nextGiven(
  state: GivenAgain,
  now: number
): { readonly next?: InMemory; readonly at?: number } {
  const times = entriesOf(state).flatMap((entry) => {
    const { place } = entry;
    if (place.kind === "open") return [];
    return [{ entry, at: place.kind === "put-off" ? place.at + PUT_OFF_MS : now }];
  });
  const due = times.find(({ at }) => at <= now);
  if (due !== undefined) return { next: due.entry };
  return times.length === 0 ? {} : { at: Math.min(...times.map(({ at }) => at)) };
}

export function openGiven(
  state: GivenAgain,
  entry: InMemory,
  call: number,
  now: number
): GivenAgain {
  const place = { kind: "open", call, old: false } as const;
  return change(state, entry.key, { ...entry, place, since: entry.since ?? now });
}

/** @internal The text of a CI event, or the reason why there is none. */
export type CiText = { readonly body: string } | { readonly ciWithoutText: CiWithoutText };

export function withText(state: GivenAgain, pair: string, text: CiText): GivenAgain {
  const one = state.unfinished.get(pair);
  if (one === undefined || !isInMemory(one)) return state;
  if ("ciWithoutText" in text) return change(state, pair, { ...one, ...text });
  return change(state, pair, { ...one, item: { ...one.item, ...text } });
}

export function finishGiven(state: GivenAgain, pair: string): GivenAgain {
  const unfinished = new Map(state.unfinished);
  unfinished.delete(pair);
  return {
    ...state,
    unfinished,
    done: new Set(state.done).add(pair),
    unconfirmed: new Set(state.unconfirmed).add(pair),
  };
}

export const isAmong = (copies: readonly NamedCopy[], { seq, session }: NamedCopy): boolean =>
  copies.some((one) => one.seq === seq && one.session === session);

/** @internal The copies of this message whose text has ended, as far as they have been asked for. */
export function endedGiven({ unfinished }: GivenAgain, pair: string): readonly NamedCopy[] {
  const one = unfinished.get(pair);
  return one !== undefined && isInMemory(one) ? (one.ended ?? []) : [];
}

/** @internal A copy of this message that was given again at the same time, and that is neither settled nor one of `but`. */
export function otherGiven(
  { stretches, unfinished }: GivenAgain,
  pair: string,
  but: readonly NamedCopy[]
): SessionGivenCopy | undefined {
  const one = unfinished.get(pair);
  if (one === undefined || !isInMemory(one)) return undefined;
  return [...stretches.values()]
    .flatMap(({ copies, session }) =>
      copies
        .filter((copy) => copy.pair === pair && !copy.isSettled)
        .map(({ seq, log_id, log_seq }) => ({ ...one.item, session, seq, log_id, log_seq }))
    )
    .find((copy) => !isAmong(but, copy));
}

/** @internal The message goes on with the `next` copy. One that `isHidden` is settled, and without another one a later page can
 * still bring the message. */
export function moveGiven(
  state: GivenAgain,
  pair: string,
  {
    copy: { seq, session },
    isHidden,
    ended,
  }: {
    readonly copy: NamedCopy;
    readonly isHidden: boolean;
    readonly ended: readonly NamedCopy[];
  },
  next: SessionGivenCopy | undefined
): GivenAgain {
  const one = state.unfinished.get(pair);
  if (one === undefined || !isInMemory(one)) return state;
  const unfinished = new Map(state.unfinished);
  if (next !== undefined) unfinished.set(pair, { ...one, item: next, ended });
  else if (isHidden) unfinished.delete(pair);
  const name = stretchOf({ given_at: one.item.given_at, session });
  const stretch = state.stretches.get(name);
  if (!isHidden || stretch === undefined) return { ...state, unfinished };
  const copies = stretch.copies.map((copy) =>
    copy.seq === seq && copy.pair === pair ? { ...copy, isSettled: true as const } : copy
  );
  const stretches = new Map(state.stretches).set(name, { ...stretch, copies });
  return { ...state, unfinished, stretches };
}

const ofCall = (state: GivenAgain, call: number): InMemory | undefined =>
  entriesOf(state).find(({ place }) => place.kind === "open" && place.call === call);

/** @internal Every word but "not now" finishes the message, and no refusal follows one. Gives nothing where the call is none of these. */
export function takeGivenWord(
  state: GivenAgain,
  { call, word }: { readonly call: number; readonly word: HostWord },
  now: number,
  calls: number
): GivenAgain | undefined {
  const entry = ofCall(state, call);
  if (entry?.place.kind !== "open") return undefined;
  if (word !== "not-now") return finishGiven(state, entry.key);
  if (entry.place.old) return prune(change(state, entry.key, { droppedBy: calls }));
  return change(state, entry.key, { ...entry, place: { kind: "put-off", at: now } });
}

/** @internal As `markFailed` for the row. */
export function failGiven(
  state: GivenAgain,
  call: number
): { readonly state: GivenAgain; readonly isNews: boolean } {
  const entry = ofCall(state, call);
  if (entry === undefined) return { state, isNews: true };
  return { state: change(state, entry.key, { ...entry, failed: true }), isNews: !entry.failed };
}

/** @internal What a receipt names: in each stretch the last copy before the first one that is not finished. */
export const finishedGiven = ({ stretches, done }: GivenAgain): readonly SessionGivenId[] =>
  [...stretches.values()].flatMap(({ given_at, session, copies }) => {
    const first = copies.findIndex(({ isSettled, pair }) => !isSettled && !done.has(pair));
    const last = (first === -1 ? copies : copies.slice(0, first)).at(-1);
    return last === undefined ? [] : [{ given_at, session, seq: last.seq }];
  });

/** @internal What is finished and no answered receipt covers, in the words that `knowGiven` takes in the session after this one. */
export const uncoveredGiven = ({ unconfirmed }: GivenAgain): readonly string[] => [...unconfirmed];

/** @internal Whether an id that the session before has handed on is one of `uncoveredGiven`, and not that of an ordinary message. */
export const isOfGiven = (id: string): boolean => id.includes(" ");

/** @internal An earlier session has finished these. */
export const knowGiven = (state: GivenAgain, ids: readonly string[]): GivenAgain => ({
  ...state,
  done: new Set([...state.done, ...ids]),
  unconfirmed: new Set([...state.unconfirmed, ...ids]),
});

/** @internal A receipt that named these is answered. A read after that answer brings what the service still has. */
export function confirmGiven(
  state: GivenAgain,
  named: readonly SessionGivenId[],
  calls: number
): GivenAgain {
  if (named.length === 0) return state;
  const stretches = new Map(state.stretches);
  const confirmed = new Map(state.owed?.confirmed);
  const covered = new Set<string>();
  for (const id of named) {
    const name = stretchOf(id);
    const before = confirmed.get(name) ?? 0n;
    confirmed.set(name, id.seq > before ? id.seq : before);
    const stretch = stretches.get(name);
    if (stretch === undefined) continue;
    const isCovered = ({ isSettled, pair, seq }: StretchCopy): boolean =>
      seq <= id.seq && (isSettled === true || state.done.has(pair));
    for (const { pair } of stretch.copies.filter(isCovered)) covered.add(pair);
    const copies = stretch.copies.filter((copy) => !isCovered(copy));
    if (copies.length === 0) stretches.delete(name);
    else stretches.set(name, { ...stretch, copies });
  }
  const left = namedIn(stretches);
  const unconfirmed = new Set(
    [...state.unconfirmed].filter((pair) => !covered.has(pair) || left.has(pair))
  );
  return { ...state, stretches, unconfirmed, owed: { after: calls, confirmed } };
}

/** @internal A heartbeat says that something given again is not confirmed, or that a copy can still come. That needs a read only
 * where nothing given again is known, or something has left the memory: else the answer to the receipt for what is known starts
 * the next read. */
export function hearGiven(state: GivenAgain, calls: number): GivenAgain {
  const isMissing = [...state.unfinished.values()].some((one) => !isInMemory(one));
  if (state.owed !== undefined || (state.stretches.size > 0 && !isMissing)) return state;
  return { ...state, owed: { after: calls, confirmed: new Map() } };
}
