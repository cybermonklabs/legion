import type {
  SessionMailCopy,
  SessionMailPage,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import {
  acknowledge,
  hearReach,
  isComplete,
  type Mailbox,
  newMailbox,
  pageShown,
  type ReadCall,
  type ReadWish,
  type ReceiptCall,
  readCall,
  standingPlace,
  takePage,
  whyRead,
} from "./mailbox";

/** @internal What belongs to one mailbox alone. The facts of the one read for all of them stand in the session's own mailbox. */
type Facts = Pick<
  Mailbox,
  | "session"
  | "reading"
  | "readsFrom"
  | "number"
  | "passed"
  | "dropped"
  | "reach"
  | "answered"
  | "sentPlace"
>;

export interface OtherMailboxes {
  readonly read: ReadonlyMap<string, Facts>;
  /** @internal How many answers have said whose mailboxes are read. The answer to a call from before the last one says it no more. */
  readonly words: number;
}

/** @internal The session's own mailbox, and those of the replaced sessions that it reads beside it. */
export interface Mailboxes {
  readonly mailbox: Mailbox;
  readonly others: OtherMailboxes;
}

export const NO_OTHERS: OtherMailboxes = { read: new Map(), words: 0 };

/** @internal The most replaced sessions that one call can name. */
export const MOST_OTHERS = 64;

/** @internal A replaced session's mailbox has the service's `mailbox_id` and that session in its name, since one `mailbox_id` stands for
 * the mailboxes of all sessions. The session's own has the `mailbox_id` alone. */
const boxOf = (store: string, session: string): string => `${store} ${session}`;

export const storeOf = (box: string): string => box.split(" ", 1)[0] ?? box;

export const boxOfCopy = (
  { mailbox }: Mailboxes,
  store: string,
  { session }: Pick<SessionMailCopy, "session">
): string => (session === mailbox.session ? store : boxOf(store, session));

function seen(own: Mailbox, facts: Facts): Mailbox {
  const { answered, sentPlace, otherStores, isReadOwed, hasNumberAhead, store, ...shared } = own;
  return {
    ...shared,
    ...facts,
    ...(store === undefined ? {} : { store: boxOf(store, facts.session) }),
    doubted: new Set(),
    leftStores: new Map(),
    hasMore: false,
  };
}

function factsOf(one: Mailbox): Facts {
  const { session, reading, readsFrom, number, passed, dropped, reach, answered, sentPlace } = one;
  return {
    session,
    reading,
    readsFrom,
    number,
    passed,
    dropped,
    reach,
    ...(answered === undefined ? {} : { answered }),
    ...(sentPlace === undefined ? {} : { sentPlace }),
  };
}

export const othersOf = ({ mailbox, others }: Mailboxes): readonly Mailbox[] =>
  [...others.read.values()].map((facts) => seen(mailbox, facts));

export const allOf = (state: Mailboxes): readonly Mailbox[] => [state.mailbox, ...othersOf(state)];

export const mailboxOf = (state: Mailboxes, box: string): Mailbox | undefined =>
  allOf(state).find(({ store }) => store === box);

/** @internal A page of this connection has come. */
export const isAnyRead = ({ mailbox, others }: Mailboxes): boolean =>
  mailbox.reading !== "none" || [...others.read.values()].some(({ reading }) => reading !== "none");

/** @internal The session's own mail comes after that of the replaced sessions, and a page of theirs stands. */
export const isBehindOthers = ({ mailbox, others }: Mailboxes): boolean =>
  mailbox.reading !== "stands" &&
  [...others.read.values()].some(({ reading }) => reading === "stands");

/** @internal A message that is finished and confirmed in one mailbox can still come in another one, so it stays known. */
function stillKnown(
  before: Mailbox["identities"],
  after: Mailbox["identities"]
): Mailbox["identities"] {
  const gone = [...before].filter(
    ([id, { completed }]) => completed !== undefined && !after.has(id)
  );
  if (gone.length === 0) return after;
  const known = new Map(after);
  for (const [id] of gone) known.set(id, { numbers: new Map(), completed: "library" });
  return known;
}

function inOther(state: Mailboxes, facts: Facts, act: (one: Mailbox) => Mailbox): Mailboxes {
  const { mailbox, others } = state;
  const { identities, lastHandled, ...next } = act(seen(mailbox, facts));
  return {
    mailbox: {
      ...mailbox,
      lastHandled,
      identities: stillKnown(mailbox.identities, identities),
    },
    others: {
      ...others,
      read: new Map(others.read).set(facts.session, factsOf({ ...next, identities, lastHandled })),
    },
  };
}

const inOthers = (
  state: Mailboxes,
  act: (one: Mailbox) => Mailbox,
  isMeant: (session: string) => boolean = () => true
): Mailboxes =>
  [...state.others.read.values()]
    .filter(({ session }) => isMeant(session))
    .reduce((all, facts) => inOther(all, facts, act), {
      mailbox: state.mailbox,
      others: state.others,
    });

export const inEach = (state: Mailboxes, act: (one: Mailbox) => Mailbox): Mailboxes =>
  inOthers({ ...state, mailbox: act(state.mailbox) }, act);

function newFacts(session: string, readsFrom: number): Facts {
  return factsOf({ ...newMailbox(session), readsFrom });
}

/** @internal Under another `mailbox_id` each mailbox begins anew. Only reads after `readsFrom` count for it. */
export const beginAnew = (
  { mailbox, others }: Mailboxes,
  readsFrom = mailbox.reads
): Mailboxes => ({
  mailbox,
  others: {
    ...others,
    read: new Map(
      [...others.read.keys()].map((session) => [session, newFacts(session, readsFrom)])
    ),
  },
});

/** @internal An answer has said whose mailboxes are read now. It counts only if its call went out after the last answer that said so.
 * Where it can lack some of them, those stay. */
export function nowRead(
  state: Mailboxes,
  {
    sessions,
    words,
    isWhole = true,
    readsFrom = state.mailbox.reads,
  }: {
    readonly sessions: Iterable<string>;
    readonly words: number;
    readonly isWhole?: boolean;
    readonly readsFrom?: number;
  }
): Mailboxes & { readonly come: readonly string[]; readonly gone: readonly string[] } {
  const { mailbox, others } = state;
  const named = new Set(sessions);
  named.delete(mailbox.session);
  if (words !== others.words || named.size + others.read.size === 0)
    return { mailbox, others, come: [], gone: [] };
  const come = [...named].filter((session) => !others.read.has(session));
  const gone = isWhole ? [...others.read.keys()].filter((session) => !named.has(session)) : [];
  const read = new Map(others.read);
  for (const session of gone) read.delete(session);
  for (const session of come) read.set(session, newFacts(session, readsFrom));
  return {
    mailbox: come.length + gone.length === 0 ? mailbox : waitsOver(mailbox, readsFrom),
    others: { read, words: others.words + 1 },
    come,
    gone,
  };
}

/** @internal A page does not say for which mailbox its wait is. So where one comes or goes, the next read goes at once. */
const waitsOver = (state: Mailbox, readsFrom: number): Mailbox => ({
  ...state,
  waits: state.waits.map((wait) => (wait.read > readsFrom ? wait : { ...wait, until: -Infinity })),
});

export const hearNewest = (state: Mailboxes, newest: ReadonlyMap<string, bigint>): Mailboxes =>
  inEach(state, (one) => hearReach(one, one.store ?? "", newest.get(one.session) ?? 0n));

/** @internal One read goes for all mailboxes. It names a number for each whose reading stands, and the others begin at their place. */
export function readOfAll(state: Mailboxes, wish: ReadWish): ReadCall | undefined {
  const { mailbox } = state;
  const others = othersOf(state);
  const all = { ...wish, isBehind: others.some(({ reading }) => reading === "stands") };
  const why = [mailbox, ...others]
    .map((one) =>
      whyRead(one, one === mailbox ? all : { ...all, gaps: false, givenAgain: false })
    )
    .find((reason) => reason !== undefined);
  if (why === undefined) return undefined;
  const call = readCall(mailbox, why);
  if (mailbox.store === undefined || mailbox.otherStores !== undefined) return call;
  const onward = others.flatMap((one) => {
    const from = readCall(one, why).after.get(one.session);
    return from === undefined ? [] : [[one.session, from] as const];
  });
  if (onward.length === 0) return call;
  return {
    ...call,
    mailbox_id: mailbox.store,
    after: new Map([...call.after, ...onward.slice(0, MOST_OTHERS)]),
  };
}

/** @internal What a page says of one replaced session's mailbox, as a page of that mailbox alone. */
function pageOf(page: SessionMailPage, { session, store = "" }: Mailbox): SessionMailPage {
  const { retry_after_ms, gaps_full, more_mailboxes, ...rest } = page;
  return {
    ...rest,
    mailbox_id: store,
    through: new Map([...page.through].filter(([name]) => name === session)),
    copies: page.copies.filter((copy) => copy.session === session),
    gaps: page.gaps
      .filter((gap) => gap.session === session)
      .map((gap) => (gap.mailbox_id === page.mailbox_id ? { ...gap, mailbox_id: store } : gap)),
    more: false,
  };
}

function readOf(read: ReadCall, { store = "" }: Mailbox): ReadCall {
  const { isFirst, reach, mailbox_id, ...rest } = read;
  return { ...rest, ...(mailbox_id === undefined ? {} : { mailbox_id: store }) };
}

/** @internal Each replaced session's mailbox takes its part of a page. `tries` are the reads that were out when it came. */
export function takeOthersPage(
  state: Mailboxes,
  read: ReadCall,
  page: SessionMailPage,
  {
    keep,
    tries,
    now,
    random,
  }: {
    readonly keep: ReadonlySet<string>;
    readonly tries: Mailbox["tries"];
    readonly now: number;
    readonly random: () => number;
  }
): { readonly state: Mailboxes; readonly copies: readonly SessionMailCopy[] } {
  const copies: SessionMailCopy[] = [];
  const next = inOthers(
    state,
    (one) => {
      const taken = takePage(
        { ...one, tries },
        readOf(read, one),
        pageOf(page, one),
        keep,
        now,
        random
      );
      copies.push(...taken.copies);
      return taken.state;
    },
    (session) => page.through.has(session)
  );
  return { state: next, copies };
}

export interface ReceiptOfAll extends ReceiptCall {
  /** @internal As `shown`, for each replaced session. */
  readonly othersShown?: ReadonlyMap<string, bigint>;
}

const receiptOf = (receipt: ReceiptOfAll, { session, store = "" }: Mailbox): ReceiptCall => {
  const shown = receipt.othersShown?.get(session);
  return { mailbox_id: store, gaps: [], ...(shown === undefined ? {} : { shown }) };
};

/** @internal A page has come while this receipt is out. */
export function shownToReceipt<Receipt extends ReceiptOfAll>(
  state: Mailboxes,
  receipt: Receipt,
  read: ReadCall,
  page: SessionMailPage
): Receipt {
  const { session } = state.mailbox;
  const own = { ...page, copies: page.copies.filter((copy) => copy.session === session) };
  const next = pageShown(state.mailbox, receipt, read, own);
  if (receipt.mailbox_id !== page.mailbox_id || state.mailbox.store !== page.mailbox_id)
    return next;
  const shown = othersOf(state).flatMap((one) => {
    const part = pageShown(one, receiptOf(receipt, one), readOf(read, one), pageOf(page, one));
    return part.shown === undefined ? [] : [[one.session, part.shown] as const];
  });
  return shown.length === 0 ? next : { ...next, othersShown: new Map(shown) };
}

/** @internal The places that the answer to a receipt names for the mailboxes of the replaced sessions. */
export const acknowledgeOthers = (
  state: Mailboxes,
  receipt: ReceiptOfAll,
  places: ReadonlyMap<string, SessionPlace>,
  now: number
): Mailboxes =>
  inOthers(
    state,
    (one) => {
      const spot = places.get(one.session);
      return spot === undefined ? one : acknowledge(one, receiptOf(receipt, one), spot, now);
    },
    (session) => places.has(session)
  );

export const standingPlaces = (state: Mailboxes): ReadonlyMap<string, SessionPlace> =>
  new Map(
    allOf(state).flatMap((one) => {
      const place = standingPlace(one);
      return place === undefined ? [] : [[one.session, place] as const];
    })
  );

/** @internal How many calls of the host the finished messages of the replaced sessions take. Each takes one until a receipt for it is
 * answered, so that no more than 16 can reach two sessions. One behind a message that still waits has not had its turn. */
export function takenSlots(
  state: Mailboxes,
  waiting: readonly { readonly store: string; readonly seq: bigint }[]
): number {
  return othersOf(state).reduce((count, one) => {
    const first = waiting
      .filter(({ store }) => store === one.store)
      .reduce<bigint | undefined>(
        (lowest, { seq }) => (lowest === undefined || seq < lowest ? seq : lowest),
        undefined
      );
    const taken = one.passed.filter(
      ({ message_id: id, seq }) =>
        id !== undefined &&
        isComplete(one, id) &&
        seq > (one.answered?.seq ?? -1n) &&
        (first === undefined || seq < first)
    );
    return count + taken.length;
  }, 0);
}

/** @internal Whether an answered receipt covers a message in each mailbox in which it is known. */
export function isCovered(state: Mailboxes, numbers: ReadonlyMap<string, bigint>): boolean {
  const answered = new Map(
    allOf(state).map(({ store = "", answered: place }) => [store, place?.seq ?? -1n])
  );
  return [...numbers].every(([box, seq]) => seq <= (answered.get(box) ?? -1n));
}

/** @internal The messages that the host has handled, or an earlier session, and that no answered receipt covers. */
export function uncovered(state: Mailboxes): readonly string[] {
  const read = new Set(allOf(state).map(({ store }) => store));
  const isConfirmed = (numbers: ReadonlyMap<string, bigint>): boolean => {
    const present = [...numbers].filter(([box]) => read.has(box));
    return present.length > 0 && isCovered(state, new Map(present));
  };
  return [...state.mailbox.identities]
    .filter(
      ([, { completed, numbers }]) =>
        (completed === "host" || completed === "before") && !isConfirmed(numbers)
    )
    .map(([id]) => id);
}
