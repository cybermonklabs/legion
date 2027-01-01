import { type Mailboxes, othersOf } from "./other-mailboxes";

/** @internal Where the row has a message: at the host, waiting for its turn, or only known until a page brings it again. */
export type PlaceInRow = "open" | "waiting" | "gone";

export interface Room {
  /** @internal For what lies in no mailbox of a replaced session. */
  readonly isFree: boolean;
  readonly mayGo: (id: string) => boolean;
}

interface Box {
  readonly numbers: ReadonlyMap<string, bigint>;
  /** @internal What this host has finished, and no answered receipt covers. */
  readonly had: readonly string[];
  /** @internal The number of the first message that waits. */
  readonly waitsFrom?: bigint;
  /** @internal The first unfinished message, where it waits and such finished ones lie behind it. */
  readonly holding?: string;
  /** @internal A receipt gives a call back, now or once the host has answered. */
  readonly isFreeing: boolean;
}

function boxesOf(state: Mailboxes, places: ReadonlyMap<string, PlaceInRow>): readonly Box[] {
  return othersOf(state).map(({ answered, identities, passed }) => {
    const numbers = new Map<string, bigint>();
    const had: string[] = [];
    let waitsFrom: bigint | undefined;
    let first: string | undefined;
    let isFreeing = false;
    for (const { message_id: id, seq } of passed) {
      if (id === undefined) continue;
      numbers.set(id, seq);
      const completed = identities.get(id)?.completed;
      if (completed === undefined) {
        first ??= id;
        if (places.get(id) === "waiting") waitsFrom ??= seq;
      } else if (completed === "host" && seq > (answered?.seq ?? -1n)) {
        had.push(id);
        isFreeing ||= first === undefined;
      }
    }
    const place = first === undefined ? undefined : places.get(first);
    return {
      numbers,
      had,
      ...(waitsFrom === undefined ? {} : { waitsFrom }),
      ...(first !== undefined && place === "waiting" && had.length > 0 ? { holding: first } : {}),
      isFreeing: isFreeing || place === "open",
    };
  });
}

/** @internal Which messages the host may get now. A message of a replaced session that it has finished keeps its call until a receipt
 * covers it, so that no more than `hostCalls` can reach two sessions, as far as the pages have shown their mailboxes. No receipt
 * covers one behind a message that still waits, so such a one leaves the last call to others, whose call comes back. Where nothing
 * else can give a call back, the message that holds the finished ones back goes without a free call. */
export function roomAtHost(
  state: Mailboxes,
  places: ReadonlyMap<string, PlaceInRow>,
  open: number,
  hostCalls: number
): Room {
  const boxes = boxesOf(state, places);
  const left = hostCalls - open - new Set(boxes.flatMap(({ had }) => had)).size;
  const isBehindWaiting = (id: string): boolean =>
    boxes.some(
      ({ numbers, waitsFrom }) => waitsFrom !== undefined && (numbers.get(id) ?? 0n) > waitsFrom
    );
  const hasCall = (id: string): boolean => left > (isBehindWaiting(id) ? 1 : 0);
  const waiting = [...places].flatMap(([id, place]) => (place === "waiting" ? [id] : []));
  const openOfOthers = [...places].filter(
    ([id, place]) => place === "open" && boxes.some(({ numbers }) => numbers.has(id))
  ).length;
  const isStuck =
    open < hostCalls &&
    open === openOfOthers &&
    !boxes.some(({ isFreeing }) => isFreeing) &&
    !waiting.some(hasCall);
  const holding = isStuck ? boxes.flatMap((one) => one.holding ?? []) : [];
  const first = holding.filter((id) => !isBehindWaiting(id));
  const goAnyway = new Set(first.length > 0 ? first : holding);
  return { isFree: left > 0, mayGo: (id) => hasCall(id) || goAnyway.has(id) };
}
