import type { RoleCatchupAnswer, RoleMailCopy } from "@legion/contracts/envoy-native";
import type { RefusalReason, RoleItem, RoleWord } from "./host";

/** The most calls of the host that are open for one role, also across two holds of it. */
export const HOST_CALLS_MAX = 16;
/** How long after the host's last answer an item that it put off is given again. */
export const PUT_OFF_MS = 5_000;

type RoleMailPage = Extract<RoleCatchupAnswer, { readonly result: "page" }>;

/** What a message's text is to this release: one that it knows, one of a newer format, which stays
 *  in the mailbox, or one that no host can ever take. */
export type CopyReading = "known" | "newer" | { readonly never: RefusalReason };

/** A copy whose receipt or refusal has no answer yet. */
export type Ending = { readonly copy: string; readonly seq: bigint } & (
  | { readonly kind: "receipt" }
  | { readonly kind: "refuse"; readonly reason: RefusalReason }
);

/** `old` is a call from before the last cut. A `gone` copy was put off and comes again only if a new
 *  read brings it. No other copy waits behind it, or that one would be given first. */
type Place =
  | { readonly kind: "waiting" | "put-off" | "gone" }
  | { readonly kind: "open"; readonly call: number; readonly old: boolean };

interface Entry {
  readonly item: RoleItem;
  readonly place: Place;
  /** When the host was first given it. */
  readonly since?: number;
}

/**
 * One role's items between its mailbox and its host: the page that is held, the row that the host
 * has, and the copies whose end has no answer. It decides what is given next and what is read next.
 * The row outlives a hold of the role, since a call of the host can.
 */
export interface HandOver {
  readonly held: boolean;
  readonly row: readonly Entry[];
  readonly endings: readonly Ending[];
  /** Ended while a read was open, which can still bring them. */
  readonly endedInRead: ReadonlySet<string>;
  readonly toldNewer: ReadonlySet<string>;
  readonly savedGap: number;
  readonly calls: number;
  /** The "not-now"s that were taken in, also those of an earlier hold. A call carries this number as
   *  it stood when the call started, so the host can tell a call that started before its "not-now"
   *  was known. Only a new object starts it again. */
  readonly putOffs: number;
  readonly answeredAt: number;
  /** The host has put something off, and nothing has been given since. */
  readonly paused: boolean;
  readonly reading: boolean;
  /** Where the next page starts, while the last one said that there is more. */
  readonly next: bigint | undefined;
  /** Only a read from the start says what is unread. */
  readonly owed: boolean;
  /** A push has come since the last read began. */
  readonly asked: boolean;
}

const WAITING: Place = { kind: "waiting" };
const PUT_OFF: Place = { kind: "put-off" };
const GONE: Place = { kind: "gone" };
const NONE: ReadonlySet<string> = new Set();

export function newHandOver(): HandOver {
  return {
    held: false,
    row: [],
    endings: [],
    endedInRead: NONE,
    toldNewer: NONE,
    savedGap: 0,
    calls: 0,
    putOffs: 0,
    answeredAt: 0,
    paused: false,
    reading: false,
    next: undefined,
    owed: false,
    asked: false,
  };
}

/** The connection was lost, or the rights changed: only a new read says what is unread. An open read
 *  is given up, and its answer must not reach `takePage`. */
export function cut(state: HandOver): HandOver {
  return {
    ...state,
    row: state.row
      .map(
        (entry): Entry =>
          entry.place.kind === "open" ? { ...entry, place: { ...entry.place, old: true } } : entry
      )
      .flatMap(forgotten),
    endedInRead: NONE,
    reading: false,
    next: undefined,
    owed: true,
    asked: false,
  };
}

/** The role is held, for the first time or again. */
export function hold(state: HandOver): HandOver {
  return { ...cut(state), held: true };
}

/** The role is no longer held, so nothing of it is owed to the service. */
export function lose(state: HandOver): HandOver {
  return { ...cut(state), held: false, endings: [], toldNewer: NONE };
}

export function pushed(state: HandOver): HandOver {
  return { ...state, asked: true };
}

/** The `after` of the read that is due now, if one is. */
export function readWanted(state: HandOver): bigint | undefined {
  if (!state.held || state.reading) return undefined;
  if (state.owed) return 0n;
  if (state.next !== undefined) {
    const held = state.row.some(
      ({ place }) => place.kind === "waiting" || place.kind === "put-off"
    );
    return held ? undefined : state.next;
  }
  return state.asked && !state.row.some(isWaiting) ? 0n : undefined;
}

export function startRead(state: HandOver): { readonly state: HandOver; readonly after: bigint } {
  const after = readWanted(state);
  if (after === undefined) throw new Error("no read of the role's mail is due");
  return {
    after,
    state: { ...state, reading: true, endedInRead: NONE, asked: false },
  };
}

/** The open read goes again. The request that goes now covers what came before it. */
export function repeatRead(state: HandOver): HandOver {
  return { ...state, endedInRead: NONE, asked: false };
}

/** Takes the answer of the open read. `refusals` go out now, and `newer` are told to the host. */
export function takePage(
  state: HandOver,
  after: bigint,
  page: RoleMailPage,
  read: (mail: RoleMailCopy) => CopyReading
): {
  readonly state: HandOver;
  readonly refusals: readonly Extract<Ending, { kind: "refuse" }>[];
  readonly newer: readonly RoleMailCopy[];
} {
  if (state.owed && after !== 0n) {
    return { state: { ...state, reading: false }, refusals: [], newer: [] };
  }
  const end = page.more ? page.next : undefined;
  const brought = new Set(page.copies.map((mail) => mail.copy));
  const row = state.row.filter(({ item, place }) => {
    if (place.kind !== "gone" || item.kind === "gap") return true;
    const { copy, seq } = item.mail;
    return brought.has(copy) || seq <= after || (end !== undefined && seq > end);
  });
  const inWork = new Set([...state.endings.map((end) => end.copy), ...state.endedInRead]);
  for (const { item, place } of row) {
    if (item.kind === "copy" && place.kind !== "gone") inWork.add(item.mail.copy);
  }
  const refusals: Extract<Ending, { kind: "refuse" }>[] = [];
  const newer: RoleMailCopy[] = [];
  for (const mail of page.copies) {
    if (inWork.has(mail.copy)) continue;
    const reading = read(mail);
    if (reading === "known") put(row, mail, state.paused);
    else if (reading !== "newer") {
      refusals.push({ kind: "refuse", copy: mail.copy, seq: mail.seq, reason: reading.never });
    } else if (!state.toldNewer.has(mail.copy)) newer.push(mail);
  }
  putGap(row, page.gap_at, state.savedGap);
  return {
    state: {
      ...state,
      row,
      endings: [...state.endings, ...refusals],
      toldNewer: new Set([...state.toldNewer, ...newer.map((mail) => mail.copy)]),
      reading: false,
      next: end,
      owed: false,
    },
    refusals,
    newer,
  };
}

/** A copy stands before the first one that was stored after it. */
function put(row: Entry[], mail: RoleMailCopy, paused: boolean): void {
  const item: RoleItem = { kind: "copy", mail };
  const at = row.findIndex(
    (entry) => entry.item.kind === "copy" && entry.item.mail.seq >= mail.seq
  );
  if (at === -1) row.push({ item, place: WAITING });
  else if (isGone(row[at], mail)) row[at] = { item, place: paused ? PUT_OFF : WAITING };
  else row.splice(at, 0, { item, place: WAITING });
}

/** A gap belongs to a page and to no place among its copies, so it takes the next free one. */
function putGap(row: Entry[], at: number | null, saved: number): void {
  if (at === null || at <= saved) return;
  if (row.some(({ item }) => item.kind === "gap" && item.at === at)) return;
  const waiting = row.findIndex(isWaiting);
  row.splice(waiting === -1 ? row.length : waiting, 0, {
    item: { kind: "gap", at },
    place: WAITING,
  });
}

/**
 * Starts at most one call of the host. The caller takes in every answer that has come before it asks
 * for the next one, so nothing starts behind an item that the host has just put off. `at` is the
 * time from which more can be given without a further event.
 */
export function giveNext(
  state: HandOver,
  now: number
): {
  readonly state: HandOver;
  readonly give?: { readonly call: number; readonly item: RoleItem; readonly number: number };
  readonly at?: number;
} {
  if (!state.held) return { state };
  let { row } = state;
  if (state.paused) {
    const first = row.findIndex(({ place }) => place.kind === "put-off" || place.kind === "gone");
    if (first !== -1 && row.slice(first).some(({ place }) => place.kind === "open"))
      return { state };
    const at = state.answeredAt + PUT_OFF_MS;
    if (now < at) return { state, at };
    row = row.map((entry) =>
      entry.place.kind === "put-off" ? { ...entry, place: WAITING } : entry
    );
  }
  const open = row.filter(({ place }) => place.kind === "open").length;
  const index = row.findIndex(isWaiting);
  const entry = row[index];
  if (entry === undefined || open >= HOST_CALLS_MAX) return { state };
  const call = state.calls + 1;
  return {
    state: {
      ...state,
      row: replaced(row, index, {
        ...entry,
        place: { kind: "open", call, old: false },
        since: entry.since ?? now,
      }),
      calls: call,
      paused: false,
    },
    give: { call, item: entry.item, number: state.putOffs },
  };
}

/** The copy at `index` comes again only by a new read, and so does each one behind it. */
function reread(state: HandOver, row: readonly Entry[], index: number): HandOver {
  return {
    ...state,
    row: row.flatMap((entry, at) => (at < index ? [entry] : forgotten(entry))),
    next: undefined,
    owed: true,
  };
}

/** What is left in the row of an item that must not come again from memory. */
function forgotten(entry: Entry): Entry[] {
  if (entry.item.kind === "gap" || entry.place.kind === "open") return [entry];
  return entry.place.kind === "waiting" ? [] : [{ ...entry, place: GONE }];
}

/** Takes the host's answer to a call, or its failure as a "not-now". `end` goes out now. A second
 *  answer to one call changes nothing. */
export function takeAnswer(
  state: HandOver,
  call: number,
  word: RoleWord,
  now: number
): { readonly state: HandOver; readonly end?: Ending } {
  const index = state.row.findIndex(({ place }) => place.kind === "open" && place.call === call);
  const entry = state.row[index];
  if (entry?.place.kind !== "open") return { state };
  const { item } = entry;
  const answered = { ...state, answeredAt: now };
  if (word === "not-now") {
    const row = replaced(state.row, index, { ...entry, place: PUT_OFF });
    const putOff = { ...answered, putOffs: state.putOffs + 1, paused: true };
    const kept =
      item.kind === "gap" ||
      (!entry.place.old && !state.row.slice(0, index).some(({ place }) => place.kind === "gone"));
    return { state: state.held && kept ? { ...putOff, row } : reread(putOff, row, index) };
  }
  const row = state.row.filter((other) => other !== entry);
  if (item.kind === "gap") {
    return { state: { ...answered, row, savedGap: Math.max(state.savedGap, item.at) } };
  }
  if (!state.held) return { state: { ...answered, row } };
  const { copy, seq } = item.mail;
  const end: Ending =
    typeof word === "string"
      ? { kind: "receipt", copy, seq }
      : { kind: "refuse", copy, seq, reason: word.never };
  return { state: { ...answered, row, endings: [...state.endings, end] }, end };
}

/** The service has ended the copy, or it was gone already. */
export function ended(state: HandOver, copy: string): HandOver {
  return {
    ...state,
    endings: state.endings.filter((end) => end.copy !== copy),
    endedInRead: state.reading ? new Set([...state.endedInRead, copy]) : state.endedInRead,
  };
}

/** Since when the host has the item that it has had for the longest time, also one that it puts off
 *  again and again. */
export function hostSince(state: HandOver): number | undefined {
  const times = state.row.flatMap(({ since }) => (since === undefined ? [] : [since]));
  return times.length === 0 ? undefined : Math.min(...times);
}

/** Whether the host has answered every call. */
export function hostIsDone(state: HandOver): boolean {
  return !state.row.some(({ place }) => place.kind === "open");
}

function isWaiting(entry: Entry): boolean {
  return entry.place.kind === "waiting";
}

function isGone(entry: Entry | undefined, mail: RoleMailCopy): boolean {
  return (
    entry?.place.kind === "gone" && entry.item.kind === "copy" && entry.item.mail.copy === mail.copy
  );
}

function replaced(row: readonly Entry[], index: number, entry: Entry): readonly Entry[] {
  return row.map((other, at) => (at === index ? entry : other));
}
